# Spec

This document holds only what Markus and maragubot have explicitly agreed to write here. Nothing is added or changed without that agreement. Keep it concise.

## Terms

- **S3:** any S3-compatible object store that provides all three of the following.
  - **Strong consistency:** a read or listing always reflects every write and delete that has completed.
  - **Compare-and-swap:** a write can be made to succeed only if the object is unchanged since it was read.
  - **Create-if-absent:** a write can be made to succeed only if no object exists at that key.

## SQL

- **We write the SQL engine.** The engine parses, plans, and executes SQL itself. SQLite does not run the application's SQL.
- **SQLite is the result oracle.** Results are judged against SQLite's.
- **SQLite's plan is not part of the oracle.** s4ql plans by its own rules and does not copy SQLite's planner. Where a statement's outcome depends on the order in which rows are visited or expressions are computed, s4ql's rule for that order is written down in the roadmap, and the outcome is judged as SQLite's for that order. Everything else is judged against SQLite exactly.
- **Errors match SQLite's.** Where SQLite gives an error, s4ql gives the same result code, extended result code, and message. This holds for a statement that s4ql runs, and for text that is a syntax error in SQLite, also when it is SQL that s4ql does not support. The position of the error in the text is not promised. Text with a syntax error gets the error that SQLite gives for it on an empty database.
- **What is not supported is rejected.** A statement that s4ql does not support, and that is not a syntax error in SQLite, fails with an error of s4ql's own, which says what is not supported and cannot be taken for an error of SQLite's. This holds also where SQLite would give an error of its own for the statement, such as for a table that does not exist. SQL text that holds a NUL byte or is not valid UTF-8 is rejected in the same way, also when SQLite would give a syntax error for it.
- **A strict subset of SQLite's SQL.** Because SQLite is the oracle, the dialect is SQLite's, and everything supported is also valid SQLite.
- **SQLite's answer or an error.** For every expression, s4ql gives SQLite's answer or an error, never a different answer. It does not copy what SQLite keeps for backwards compatibility. It leans towards Go's strictness and generally refuses such expressions: arithmetic on text, integer overflow, division by zero, a comparison of values of different types, a scalar subquery that finds more than one row.
- **A statement happens in full or not at all.** A statement that fails leaves its transaction as it was before the statement, also where SQLite keeps part of the statement's changes. The transaction stays open.
- **Time and randomness come from the host.** A statement reads the host's clock once, so `'now'` has one value throughout it. Inside a transaction, each statement reads the clock again, as in SQLite. Every call for random bytes gives new bytes from the host's source of randomness.
- **Strict tables only.** Only `STRICT` tables are supported. Other restrictions may be added as they are found.
- **The `database/sql` driver is the only public API.** An application uses s4ql through Go's `database/sql`, and s4ql has no API of its own next to it.
- **Unspecified row order varies.** Where SQLite leaves the order of rows unspecified, s4ql varies it from one query to the next, so that nothing can come to depend on it. This holds for a `select` without `order by`, and for rows that tie under `order by` where s4ql sorts them. Where an index delivers the order, tied rows come in the order of that index.

Which SQL is supported today, and what comes next, is in the working document [roadmap.md](roadmap.md).

## Testing

- **Deterministic simulation.** The production code runs unchanged in a simulation where object storage, time, and randomness sit behind interfaces driven by one seed. The same seed always replays the same run, including its failures.
- **Buggify.** The production code contains marked points where, in simulation only, it does something legal but unusual, such as returning an error, adding a delay, or taking a rare branch. Each run switches on a random subset of these points, so every run stresses a different part of the code.
- **Simulation and real S3 have separate jobs.** The simulation, with a simulated object store, hunts for bugs. Real S3 checks that the simulated store behaves like the real one, and runs the integration tests.

## Concurrency

- **One write transaction at a time.** Per database, a second writer waits until the first has committed or rolled back.
- **Reads run in parallel.** Each read transaction sees one consistent state of the cache, even while a write is in progress. The number of connections in the database pool sets how many reads run at once.

## Constraints

- **Many databases per bucket.** Each database is a key prefix, so one S3 bucket can hold many databases. This enables one database per user, and it suits write-heavy workloads by spreading them across databases. The common case is still one database, meaning one prefix.
- **ACID is per database.** Transactions are ACID within one database, and no transaction spans databases.
- **Always a lease.** An instance must hold the database's lease to read or write, and there is no mode without it. The lease is recorded in the database's manifest, the object `manifest.json` under its prefix, and has a timeout. Every write renews it, and so does a periodic renewal. By default the lease lasts 30 seconds and is renewed 20 seconds after the last renewal.
- **The lease belongs to a running process.** The holder is identified by a random ID that the process holds in memory. A clean shutdown releases the lease; otherwise it times out.
- **The holder keeps the lease.** While the holder keeps renewing the lease, no other instance can take it. Another instance gets the lease only after the holder has released it or it has timed out.
- **The lease times out when the manifest stands still.** The manifest records how long the lease lasts, and every renewal changes it by writing a new random value. Another instance takes the lease only after it has watched the manifest stay unchanged for longer than that, by its own monotonic clock. No instance compares its clock with another's. An instance that starts after a crash therefore waits at least one lease duration before it serves.
- **Clocks affect only reads.** Before a read, the holder checks that less than the lease's duration has passed since it sent its last renewal, by its wall clock and by its monotonic clock, and both must show it. If an instance measures time wrongly, a read can miss the commits of a newer holder. Writes are never affected, because S3 checks the manifest swap.
- **An instance without a valid lease refuses and keeps trying.** Reads and new write transactions fail at once with a temporary error. A commit that is under way succeeds only if its manifest swap still succeeds. When the instance finds that it has lost the lease, a write transaction that is open and not committing fails: it is rolled back, and its statements and its commit get the same temporary error, so that it does not keep the instance from getting the lease again. A write transaction of an instance whose lease has only run out by the clocks is not rolled back: its statements fail in the same way until the lease is renewed, and its commit is decided by the manifest swap. The instance keeps trying to get the lease, catches up its cache when it gets it, and then serves again. This holds at startup, when S3 cannot be reached, and while another instance holds the lease, so a spare instance is a normal state.
- **Opening does not wait for the lease.** Opening a database fails only on local problems. A separate call waits until the instance serves.
- **Reads come from the local cache.** While an instance holds the lease, it reads from its local cache without contacting S3. Writes go to S3.
- **The local cache is a SQLite database.** It holds the same tables and rows as the database, and the engine uses it as its local row store. S3 holds the truth in our own format, and the cache can be rebuilt from it at any time. That the cache is SQLite is a detail of the implementation and can change: nothing stored in S3 and nothing an application sees depends on SQLite's file format or on the cache's layout.
- **S3 holds a log.** The database in S3 is a log of immutable commit objects, one per commit. Every commit object is kept, so the whole history can be read and replayed from the first commit.
- **The log is a linked list.** Each commit object is named by the SHA-256 checksum of its content, with no metadata in the name, and records the name of the commit object before it, its parent. The manifest points only to the newest commit object. As with a branch in git, that one pointer identifies the whole history, and a reader can verify every commit object against its name.
- **A snapshot shortens opening, and replaces nothing.** A snapshot holds the schema and every row of the database as of one commit, in our own format, and the manifest names it. An instance with an empty cache starts from the newest snapshot and applies the commits after it. An instance that has a cache always catches up by applying commits. A snapshot is written by the instance that holds the lease and is trusted as a commit is. The log stays the truth.
- **Commit objects are row-based.** A commit object records results, not statements: the rows a commit inserted or changed, the keys of the rows it deleted, and its schema changes, as the net effect of the commit. Replaying the log applies these results and does not run SQL.
- **Statements are kept as annotations.** Next to the results, a commit object stores the text of the SQL statements that produced them, without their parameters. They are annotations, not the truth, and replay never depends on them.
- **Storage formats are compatible across versions.** Every version of s4ql reads what any older version wrote. An older version that meets something it does not know skips it only where that cannot change the data, such as an annotation. Otherwise it refuses, and asks for a newer version. Commit objects are encoded with Protocol Buffers.
- **A stored expression keeps its meaning.** Where the database stores an expression to compute later, such as the default of a column, every later version of s4ql computes it by the rules under which it was stored. A change to what an operator or a function does never changes what an existing database computes.
- **The storage formats are drafts until version 1.** While s4ql is in development, the formats can change in any way, and what is stored carries version 0. The compatibility rule holds from version 1 on.
- **The manifest maps branch names to log pointers.** The map is named `branches` and has one entry, `main`. Other branches are not designed yet, but can be added later as further entries.
- **The manifest has a format version.** A `version` field says which version of the manifest format it uses.
- **The manifest swap is the commit.** A commit uploads the transaction's changes as a new commit object, then replaces `manifest.json` with a compare-and-swap so that it lists that commit object. The transaction is committed when the swap succeeds, and not before.
- **A transaction that is too large fails at its commit.** A transaction whose commit object is larger than the store takes in one write is not committed, and its commit fails at once with an error that says so. The limit is 5 GiB, or less on a store that takes less.
- **Our own SQLite binding.** The cache and the oracle use the official SQLite C code, at a version we pin, through a small cgo binding of our own. The module therefore needs cgo.
- **The cache is never ahead of S3.** A commit swaps the manifest first and commits to the cache second. The cache records the name of the last commit object it has applied, in the same local transaction as the rows. An instance whose cache is behind the manifest applies the missing commit objects before it serves anything. A cache whose recorded position is not in the log is refused loudly, not rebuilt silently.
- **A commit is acknowledged once S3 has it.** `Commit` returns success if the manifest swap succeeded. Before it returns, the instance commits the transaction to the local cache, or stops if that fails. A read that starts after a commit is acknowledged therefore always sees it.
- **An unknown commit outcome is resolved from S3.** If the manifest swap ends without an answer, the instance asks S3 until it knows. The transaction is committed if and only if its commit object is in the log. `Commit` returns an "outcome unknown" error only if the caller gives up first, or if the instance has to look for the transaction in a log that it cannot read. The instance then serves nothing until it knows.
- **A local I/O failure stops the instance.** If reading or writing the local cache fails, the instance stops serving for good. Running reads and waiting writes fail, and every later call returns an error that carries the cause. It then tries once to release the lease. It does not retry, and it does not reopen itself. Closing a connection or the database is the exception: it does not fail because of the stop. A statement that committed before the stop is still reported as committed, and the rows it returns are still given.
- **Recovery from a stop is a normal start.** The application reopens the database, and the instance catches the cache up from its recorded position, as after a crash. If the cache cannot be opened, the start fails, and the cache is not rebuilt automatically.
- **One commit at a time.** Commits to a database happen strictly one after another, and the storage enforces this, not the lease or a clock. Only the lease holder writes, and any instance can become the holder.
