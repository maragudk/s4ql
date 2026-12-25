# What do other engines do: finding the commits after a position in a long log

Date: 2026-12-25. Asked by the lead for Markus (WDOED). The question: **in a log of immutable objects in an object store, how does a reader that holds a position find the entries after it, cheaply, when the log is very long?** It feeds question 6 of [snapshots-2026-12-25.md](snapshots-2026-12-25.md).

**Decided while this was written,** by Markus: "Definitely not metadata in names! Names are set." So option C, a number in the key, is out in every form. It stays in the tables because he asked what others do. The recommendation chooses among:

- **A:** list the prefix, and use the times of last change as a hint.
- **B:** one extra pointer to an older ancestor in each commit object.
- **D:** an index object, a list of commit names, which is itself named by its checksum and which the manifest names. (New here. The snapshots note uses other letters in places.)

**Studied:** s4ql `main` at 28bc4386. Other projects at the head of their default branches on 2026-12-25, by their specifications and source.

**Marks:** **[D]** read in documentation. **[C]** read in source code. **[M]** a model run here. **[I]** inferred. **[S]** only from a search result or an earlier note, not opened again. An unmarked cell of a table is explained in the section below it.

## Summary

- **Most systems whose log lives in an object store put a number in the name.** Of the 33 systems in the table, 9 use a number alone, 5 a number and something unique, 13 a content hash alone, and 6 opaque or allocated IDs with the order kept in a metadata service. **None puts a number and a content hash together in a final name.**
- **They do it because the name is their commit.** Creating file n+1 only if it is absent decides the race. s4ql decides it in the manifest swap, so it does not need the number for that. What it lacks is only the short listing.
- **Systems named by content never list to find what is new.** They walk parents, and those with long histories add a second structure. Two schools: **derived, outside the hashed objects** (git, Mercurial, restic, borg, Perkeep, Bitcoin), and **inside the hashed objects** (Dolt, Bamboo, skipchains, OrbitDB, Ethereum).
- **Recommended: B,** one pointer and the commit's number inside the content of each commit object, used only to decide what to download. The parent chain alone decides what is applied. A is then not needed for catching up.
- **Its main risk:** a wrong pointer is frozen for good, since the object is immutable. So it must stay a hint: it may cost time, and never decide what is applied or whether a commit is in the log.
- **The strongest case against B is git's own.** Git considered a number in the commit object and put it in a separate file, because it is redundant with the parents and can disagree with them. D is that design for s4ql. It is the better choice if the commit format must not change, and it can be added at any time later. B cannot be added to old commits.

## 1. Why s4ql's names carry nothing but the checksum

All in [the kickoff conversation](../conversations/2026-11-10-kickoff.txt):

- **A number as the name was proposed first and failed on leftovers** (from line 4962). "If a process uploads file N+1 and dies before the swap, that name is taken by a file that was never committed, and files are immutable." Adding a term number got: "No, I don't like that either" (line 5026). The linked list came from Markus in the same message.
- **The rule is Markus's, at lines 5139 to 5140:** "One other detail: no metadata should be in log key names. Either entirely random, or a checksum of the data in it?"
- **He gave no reason there, and none was found by a search of the other conversations.** It must not be quoted as if there were one.
- **The reasons on record are for the checksum,** and are the assistant's (lines 5197 to 5204): "A pointer to a file is also the proof of what the file must contain", "the log verifies itself by construction", and "Retried uploads resolve themselves."
- **The price was named at once** (lines 5210 to 5213): "commit numbers in the names plus a listing, is off the table. When we optimise replay later, the natural tool is extra pointers inside the files that skip further back." That is B.

## 2. The table

| system | name of an entry | how what is new is found | what decides between two writers | extra index |
|---|---|---|---|---|
| **Number alone** | | | | |
| Delta Lake, published commits | version, 20 digits | list from the last checkpoint's version | create if absent, or a catalog | `_last_checkpoint`, a hint; compacted ranges |
| Apache Paimon | `snapshot-<n>` | hint `LATEST`, then test n+1, else list | atomic create or a lock | `LATEST`, `EARLIEST`, hints |
| SlateDB | 20 digits | probe n+1, n+2, n+4 and so on, then binary search | create if absent, and epochs | the manifest gives the start |
| turbopuffer | `1`, `2`, `3` (2024) | a list; now a conditional read of a manifest [S] | compare-and-swap | a cursor of what is indexed |
| Litestream | first and last transaction, 16 hex digits each | list with `StartAfter` | a lease; the upload is unconditional | levels of merged files |
| LiteFS | the same file format | the replica sends its position to the primary | a lease in Consul | a rolling checksum tells forks apart |
| Graft | number, inverted, so that the newest sorts first | list from the front [S] | create if absent [S] | a hash inside the commit [S] |
| Transparency logs (tlog-tiles) | level and index of a tile | the signed checkpoint gives the size, so the names are computed | the log's own signer | the Merkle tree |
| PostgreSQL WAL | timeline and segment number | the next number | one server | `pg_control` |
| **Number and something unique** | | | | |
| Apache Iceberg | `<version>-<uuid>.metadata.json` | read the pointer; the file lists the snapshots | swap in a catalog | snapshot log and metadata log in the file |
| Apache Hudi | requested and completed time | list a short active timeline | a lock, and waiting out clock drift | older instants in an LSM tree with manifests |
| Neon | key range, LSN range, generation | read `index_part.json` | generations from a control plane | `index_part.json` lists every file |
| Kafka tiered storage (Aiven's plugin) | first offset and a UUID | a metadata manager | the partition's leader | the metadata manager |
| Turso's bottomless | generation, then a range of frames | list the generation | not found | none found |
| **Content hash alone** | | | | |
| git | hash | negotiation over parents | update of a ref | commit-graph, derived |
| Mercurial | hash | walk of parents | a lock on the repository [I] | local revision number, derived |
| restic | hash | list the snapshots | none needed: snapshots are independent | index files, derived |
| borg 2 | hash | list the archives | locks | index fragments, derived |
| Perkeep | hash | its index | none needed | sorted index, rebuilt on demand |
| Bitcoin | hash of the header | ask peers with a few known hashes [I] | proof of work | local height and skip pointer, derived |
| Ethereum (beacon chain) | hash | ask peers by slot [I] | consensus | recent block roots in the state |
| Dolt | hash | walk by height | swap of a root [I] | height and ancestor tree, in the commit |
| Irmin | hash | walk of parents | swap of a branch [I] | none found |
| OrbitDB (IPFS, a Merkle-CRDT) | hash | walk of `next` and `refs` | none: forks merge | `refs`, in the entry |
| Skipchains | hash | forward links | consensus | index and back links in the block |
| Bamboo | hash | compare numbers with a peer | one signing key; a fork makes the log invalid | number and skip link, in the entry |
| Nix, Bazel's cache | hash of inputs or content | not a log: "which of these are missing?" | none needed | Nix keeps a SQLite table |
| **IDs, with the order in a service** | | | | |
| Quickwit | UUID | ask the metastore | the metastore | PostgreSQL, or one JSON file for each index |
| WarpStream, Bufstream | not documented | ask the metadata service | the service | offsets to files |
| AutoMQ | object number behind a scattering prefix | ask KRaft | KRaft | offsets to objects |
| Tigris | not documented | ask FoundationDB | its transactions | the same |
| Datomic | a segment's ID | from a root | one transactor | the log is a shallow tree |

Consensus logs, for contrast: Raft names an entry by index and term, and a leader finds a follower's place by stepping back until both agree [I, from general knowledge]. PostgreSQL's files are "given ever-increasing numbers as names" ([D](https://www.postgresql.org/docs/current/wal-internals.html)). In both, one server hands out the numbers, and an entry that lost its race is overwritten. s4ql overwrites nothing.

## 3. Object-storage systems, in detail

- **Delta Lake** ([protocol](https://github.com/delta-io/delta/blob/master/PROTOCOL.md)) [D]
  - "Listing such a large directory can be prohibitively expensive." So `_last_checkpoint` points near the end, and "Due to the zero-padded encoding" a store that lists in order gives only what is newer. Files `<x>.<y>.compacted.json` merge a range.
  - **With a catalog it does what s4ql does.** A commit is staged as `<version>.<uuid>.json`, and the catalog says which one won. "The mere existence of a staged commit does not mean that the file has been ratified", and clients must not interpret that directory. A leftover harms nothing, because the pointer decides.
- **Iceberg** ([spec](https://github.com/apache/iceberg/blob/main/format/spec.md)) [D]
  - Its older scheme, a bare number claimed by a rename, "is **unsafe** in object stores" and is removed in version 4. The current one writes `<V+1>-<random-uuid>.metadata.json` and swaps a pointer.
  - A reader never lists. The file behind the pointer holds the list of snapshots, each with its parent. The list is kept short by expiring snapshots and by a limit on the metadata log.
- **Hudi** ([timeline](https://github.com/apache/hudi/blob/asf-site/website/docs/timeline.md)) [D]. The active timeline holds 20 to 30 commits by default. Older ones move to an LSM tree of files `<min>_<max>_<level>.parquet` with numbered manifests, since the archive was "expensive to access".
- **Paimon** ([snapshots](https://github.com/apache/paimon/blob/master/docs/docs/concepts/spec/snapshot.md), [`HintFileUtils`](https://github.com/apache/paimon/blob/master/paimon-core/src/main/java/org/apache/paimon/utils/HintFileUtils.java)) [D, C]. `LATEST` is believed only if snapshot n+1 does not exist. Otherwise it lists. A good example of a hint that is checked before use.
- **SlateDB** ([`store.rs`](https://github.com/slatedb/slatedb/blob/main/slatedb/src/wal/slatedb/store.rs)) [C]. `last_seen_wal_id` probes at distances 1, 2, 4 in parallel and then searches between. It "relies on the fencing protocol's contiguity invariant". An earlier note records how a collector that deleted a fence broke such a rule ([slatedb.md](slatedb.md)) [S].
- **turbopuffer.** The founder described files `1`, `2`, `3`, a conditional write of the next, and a list for each query ([podcast](https://turbopuffer.com/blog/podcast-database-from-first-principles)) [D, through an extracting tool]. In 2026 the company described a manifest and a conditional read of it instead, and advised against the list ([object-storage-architectures.md](object-storage-architectures.md)) [S]. The [architecture page](https://turbopuffer.com/docs/architecture) shows a commit by compare-and-swap [D].
- **Litestream** ([S3 client](https://github.com/benbjohnson/litestream/blob/main/s3/replica_client.go), [`replica.go`](https://github.com/benbjohnson/litestream/blob/main/replica.go)) [C]. The names let S3 skip what is older. The upload of a file has no condition; the lease has one. `calcPos` looks for gaps in the numbers and has a branch for each cause of a gap.
- **LiteFS** ([architecture](https://github.com/superfly/litefs/blob/main/docs/ARCHITECTURE.md)) [D]. After a split brain a "checksum is different even though its transaction ID could be the same". **A number alone does not identify a history.**
- **Neon** ([client](https://github.com/neondatabase/neon/blob/main/pageserver/src/tenant/remote_timeline_client.rs), [generations](https://github.com/neondatabase/neon/blob/main/docs/rfcs/025-generation-numbers.md)) [C, D]. "If a file is not referenced from `IndexPart`, it's not part of the remote storage state", and the index "avoids expensive and slow `S3 list` commands". **This is D, taken to the end:** one object that names everything, rewritten each time.
- **Bottomless** ([`replicator.rs`](https://github.com/tursodatabase/libsql/blob/main/bottomless/src/replicator.rs)) [C]. Generations are UUIDs whose time runs backwards, "that allows us to list newest generations first".
- **Kafka** ([metadata manager](https://github.com/apache/kafka/blob/trunk/storage/api/src/main/java/org/apache/kafka/server/log/remote/storage/RemoteLogMetadataManager.java), [Aiven's keys](https://github.com/Aiven-Open/tiered-storage-for-apache-kafka/blob/main/core/src/main/java/io/aiven/kafka/tieredstorage/ObjectKeyFactory.java)) [C]. The key has the offset, and yet Kafka asks a strongly consistent metadata manager, not the listing.
- **With a metadata service:** [WarpStream](https://docs.warpstream.com/warpstream/overview/architecture) [D], [AutoMQ](https://github.com/AutoMQ/automq/blob/main/s3stream/src/main/java/com/automq/stream/s3/metadata/ObjectUtils.java) [C for the key, S for the rest], [Bufstream](https://buf.build/docs/bufstream/architecture/kafka-flow) [S], [Tigris](https://www.tigrisdata.com/docs/concepts/architecture/) [D], [Quickwit](https://github.com/quickwit-oss/quickwit/blob/main/docs/configuration/metastore-config.md) [D]. The order is in a database, so the question does not arise in the bucket.
- **Datomic** ([log](https://docs.datomic.com/reference/log.html)) [D]. The log is "a shallow tree of segments", with the newest part in memory. A range of transactions is found through the tree.

**The pattern:** nobody lists a whole long log on a normal path. They list from a known number, or read one object that names the rest.

## 4. Systems with s4ql's constraint: names are content hashes

### Derived, outside the hashed objects

- **git's commit-graph** ([design](https://github.com/git/git/blob/master/Documentation/technical/commit-graph.adoc), [format](https://github.com/git/git/blob/master/Documentation/gitformat-commit-graph.adoc)) [D]
  - A "supplemental data structure" with each commit's parents and its generation number, one more than the largest among its parents. Without it "the existing object database is sufficient".
  - **It grows as a chain of files named by their own hashes,** and one small file lists those hashes in order. New commits go into a new small file. Files merge when a lower one is less than twice the size of the next. That is D, with levels.
  - **The newest commits are not in it.** They count as generation "infinity", and git walks until it reaches commits that are.
  - **It can be checked and rebuilt.** `git commit-graph verify` compares the file with the objects: checksum, parents, generations, dates ([`commit-graph.c`](https://github.com/git/git/blob/master/commit-graph.c)) [C].
  - **Why the number is not in the commit,** Jeff King in 2011 ([message](https://public-inbox.org/git/20110711161814.GC10418@sigill.intra.peff.net/)) [D]: such numbers are "redundant with the actual graph structure represented by the parent pointers, and can therefore be out of sync with the parent information. By calculating them ourselves, we know they are correct." Also, old history has none, and it "pollutes the header". A search result says that Linus Torvalds argued for the header in the same month; his messages could not be opened [S].
- **git's fetch does not list either** ([protocol](https://github.com/git/git/blob/master/Documentation/gitprotocol-pack.adoc)) [D]. The client names commits that it has until the server knows one. The "skipping" negotiator leaves growing gaps between them, by half each time ([`skipping.c`](https://github.com/git/git/blob/master/negotiator/skipping.c)) [C]. It needs a server that can compute.
- **Mercurial** numbers revisions locally, beside the hash, in an index of fixed-size records ([wiki, archived](https://wiki.mercurial-scm.org/Revlog)) [D]. The number is a position in one repository's file and no part of the identity.
- **restic** ([design](https://github.com/restic/restic/blob/master/doc/design.rst)) [D]
  - Every file but `config` is named by its SHA-256, index files too. "There may be an arbitrary number of index files", each below 8 MiB, and a new one names those that it `supersedes`.
  - The order of writing is a rule: packs, then the index, then the snapshot. A missing index entry needs a rebuild and "should not cause data loss".
- **borg 2** ([data structures](https://github.com/borgbackup/borg/blob/master/docs/internals/data-structures.rst)) [D]. The same, with fragments named by their hash. A marker object, `chunkindex-invalid`, is written before the index is touched, so that a crash leaves "do not trust this" and not a wrong index.
- **Perkeep** ([`index.go`](https://github.com/perkeep/perkeep/blob/master/pkg/index/index.go)) [C]. A sorted index whose schema change means "You need to reindex": it is always disposable.
- **Bitcoin** ([`chain.cpp`](https://github.com/bitcoin/bitcoin/blob/master/src/chain.cpp)) [C]
  - The header has no height. Each node computes it, and keeps one skip pointer, `pskip`, for each block. "Any number strictly lower than height is acceptable", with at most 110 steps for 2^18 blocks in its authors' simulations.
  - **This is B's structure, built locally after the download.** So it does not help to download.
  - The height went into the content later, by [BIP 34](https://github.com/bitcoin/bips/blob/master/bip-0034.mediawiki), for uniqueness and to "assist unconnected block validation" [D].

### Inside the hashed objects

- **Dolt** ([`commit.fbs`](https://github.com/dolthub/dolt/blob/main/go/serial/commit.fbs), [`commit_closure.go`](https://github.com/dolthub/dolt/blob/main/go/store/datas/commit_closure.go)) [C]
  - A commit holds its `height` and the hash of a tree of **all** its ancestors, sorted by height and hash. A new commit takes its parent's tree and adds one entry, so most nodes are shared.
  - The common ancestor of two commits is found by reading both trees from the newest end. The writer is trusted. `dolt fsck` reports a tree that names a commit which the parents do not reach.
- **Bamboo** ([spec](https://github.com/AljoschaMeyer/bamboo)) [D]. **The closest relative of s4ql's log:** one writer, immutable entries, each with the hash of the one before. It adds a number and one "lipmaalink" to an older entry, chosen by a formula, so that the path between any two entries is logarithmic. An entry is valid only if both links "point to the entry of the expected sequence number". So the pointer is **checkable**: the number fixes which ancestor it must be.
- **Skipchains** ([cothority](https://github.com/dedis/cothority/blob/main/skipchain/README.md)) [D]. Back links of several heights are in the hash. Forward links are added later, outside the hash, and need signatures for that reason.
- **OrbitDB** ([`log.js`](https://github.com/orbitdb/orbitdb/blob/main/src/oplog/log.js)) [C]. An entry has `next`, its parents, and `refs`, some older entries. A reader fetches both at once and checks each entry by itself. **This is B for B's purpose: more names earlier, so that downloads run in parallel.**
- **Ethereum** ([beacon chain](https://github.com/ethereum/consensus-specs/blob/master/specs/phase0/beacon-chain.md)) [C]. The state keeps the last 8,192 block roots, and an accumulated root for each batch before. [EIP-2935](https://github.com/ethereum/EIPs/blob/master/EIPS/eip-2935.md) puts the last 8,191 hashes into a contract, for clients that hold no history [D]. All nodes recompute these, so they cannot be wrong quietly.
- **Transparency logs** ([tlog-tiles](https://github.com/C2SP/C2SP/blob/main/tlog-tiles.md)) [D]. Names are positions, and trust comes from hashing the tiles up to a signed root. Full tiles never change; the right edge is published as partial tiles. A client must not ask for a partial tile that no checkpoint requires, so **the checkpoint decides, and not what exists in the store.**

### How the second structure is kept trustworthy

| | who can make it | if it is wrong | works for old entries |
|---|---|---|---|
| Derived, outside (git, restic, borg, Bitcoin) | anyone who holds the log | throw it away and rebuild | yes |
| Inside, by a formula (Bamboo) | the writer | a reader sees it when it holds both ends | no |
| Inside, free (OrbitDB, Dolt) | the writer | a reader sees only that the hash fits; Dolt has `fsck` | no |

In both schools the parents stay the truth. The difference: a derived structure can be repaired, and one inside can only be ignored.

## 5. The options under s4ql's rules

The rules: a single writer under a lease; the manifest swap decides; each commit is checked against its name and its chain before it is applied; a listing, and so any hint, says what to download and never what is applied.

| | A: listing | B: pointer in the commit | D: index object named by the manifest |
|---|---|---|---|
| **Cost of finding n commits** | the whole log: 31 s for 100,000 and 52 min for 10,000,000, with the downloads [I, snapshots note] | about 25 rounds at n = 1,000 | the walk of what is not indexed yet, then all at once |
| **Rests on** | complete listings and the store's clock, for speed only | the writer's arithmetic, for speed only | the builder, for speed only |
| **Can be checked** | no | yes: the number fixes the ancestor | yes: it must equal a stretch of the chain |
| **If it is wrong** | ask again | for good, for that commit | build it again |
| **Works for logs that exist** | yes | no | yes |
| **New parts** | a store operation in three implementations | two fields; a few names in the cache | an object type, a manifest field, a background task |
| **Two writers race** | nothing to claim | nothing to claim: the pointer is content, and the swap decides | an instance that lost the lease uploads an index, and its swap is refused |
| **Leftover of a failed commit** | is listed, downloaded, and dropped | never reached: nothing points to it, and a writer points only to commits that it applied | never listed, if built from the applied chain; a leftover index has no reference |

**C, for the record.** A bare number is taken by a leftover, as the kickoff found. A number with a checksum tolerates two objects with one number, as Delta's staged commits and Iceberg do, and the pointer decides. It would work. It adds a claim outside the hash that must agree with the content, and the names are set.

### B in numbers

A model of requests at 10 ms each, 32 at once, from 300 random positions in a log of up to 1,000,000 commits (20 positions for 20,000) [M]. The snapshots note measured only from the start of a log; this confirms it for the middle.

| commits behind | walk | B, median and worst | longest chain, worst | D, a list for every 100, median and worst | D, for every 1,000, worst |
|---|---|---|---|---|---|
| 10 | 0.1 s | 0.06, 0.10 s | 10 | 0.10, 0.10 s | 0.10 s |
| 100 | 1 s | 0.15, 0.21 s | 21 | 0.58, 1.00 s | 1.0 s |
| 1,000 | 10 s | 0.42, 0.47 s | 30 | 0.38, 0.98 s | 10 s |
| 2,000 | 20 s | 0.73, 0.79 s | 34 | 0.66, 1.00 s | 9.0 s |
| 20,000 | 200 s | 6.36, 6.37 s | 37 | 6.34, 6.34 s | 7.3 s |

B uses Myers' rule: the pointer of commit h is its parent p, or, if p's pointer and the pointer after it jump equally far, where the second one lands. Bitcoin's formula gave longer chains, up to 82 at 20,000. D's columns use fewer positions (40, and 4 for 20,000), and its worst case is the walk over the tail that no list covers.

### Recommendation: B, and no listing for catching up

- **Correctness.** Nothing that decides changes: the chain from the head is still walked in full, in memory, over checked bytes. B only makes names known earlier. The tests can say so in one sentence: with any pointer, right or wrong, the instance applies the same commits as the walk.
- **Verifiability.** With the number in the content, the rule fixes the one right ancestor. The writer checks it before the upload, and each reader that holds both ends checks it again. A listing cannot be checked at all.
- **Risk.** B adds no object, no request, no background task, and nothing to the manifest. A needs a new operation on every store, with pages, order, and staleness, and at least one store has returned stale listings (snapshots note, section 5). Its hint also fails quietly: a bucket that is copied or restored gets new times of last change, so every commit looks new [I].
- **It must come before version 1.** Old commits cannot get a pointer later. D can be added at any time, so choosing B now closes no door.

This differs from the snapshots note, which puts listing first. Its reason was that a listing needs no change of a format. Formats still break freely, and the digest changes the commit object anyway. A listing remains the tool for finding leftovers, if anything is ever deleted, and a stopgap if existing logs must open faster before the format changes.

**Why not D now.** It is git's answer, and it is repairable. But git derives the index on the machine that already holds the commits. In s4ql the reader that needs it does not, so someone must publish it, through the manifest, which is the object that must never be wrong. It also leaves a tail to walk. If snapshots come, their object may carry such a list at little extra risk.

### Rules that B needs

1. **The pointer never answers "is this commit in the log?"** `ErrCacheNotInLog` and `Tx.inLog` follow parents only. Stopping early at a skip is the tempting mistake, and deserves a planted bug.
2. **The number is checked as part of the chain:** each commit's is its parent's plus one, or the log is broken. The reader also needs it to know when a pointer goes past its position.
3. **A wrong pointer is reported and ignored, not a stop.** The data is sound and the object can never be repaired, so refusing would lock a good database for good. This is the one place where strictness costs more than it protects. The writer is the place to be strict: it refuses to upload a commit whose pointer it cannot confirm.
4. **The writer's cache keeps the chain of pointers from its head,** some dozens of names and numbers, in the same local transaction as its position.
5. **Downloads run ahead of the check, so their disk needs a limit,** as for any parallel catch-up. A large commit object delays the names inside it, and then the walk continues as today.
6. **Planted bugs:** a pointer to a leftover; one that is off by one; one past the position; a reader that applies in the order of arrival; a reader that applies what a pointer names without the chain.

## 6. Questions for Markus

1. **How are recent commits found in a very long log?** (a) An extra pointer in each commit object; (b) a separate index object that the manifest names; (c) a listing only. **Recommended: (a).** Names stay as they are in all three.
2. **May a commit object say its own number in the log, inside its content?** (a) needs it, and it makes the pointer checkable. His rule is about names, and this does not touch them, but the spec's description of a commit object would change.

## Not found, and not checked

- No system with a number and a content hash in one final name. SlateDB's first design had both in a temporary name ([RFC 1](https://github.com/slatedb/slatedb/blob/main/rfcs/0001-manifest.md)) [D].
- No public incident caused by a wrong skip pointer in a log. That is weak evidence: few systems have them in stored objects.
- How Bufstream and WarpStream name their objects; how Bottomless stops two writers; whether Irmin has an ancestor index.
- Real latency. Every time above is a model at 10 ms a request. The rounds are what carries over: at 35 ms, 30 rounds are about one second.
