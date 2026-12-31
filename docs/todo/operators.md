# Operators that sort, group, join, or hold rows

What is agreed and not built about the operators of the engine that sort, group, or join, and about the memory of an operator that holds rows, and what is open. The short statements are in the roadmap, under [Reading](../roadmap.md#reading) and [Limits of the core](../roadmap.md#limits-of-the-core). The options are in [the feature map](../research/feature-map.md), core gaps 2 and 6, and what other engines do is in [research/memory-bounds.md](../research/memory-bounds.md).

- **Agreed with Markus on 2026-11-24.** The engine groups rows in Go and will join them in Go too. Both use the ordered scans and key lookups of the cache. When no index delivers the order of a scan, SQLite sorts the rows and can spill to a temporary file ([the engine's README](../../internal/engine/README.md#the-operators), and the measurements in the research note). The option that Markus did not take was to group and join in the cache's SQLite.
- **Agreed with Markus on 2026-11-24, not built: a limit on the memory of an operator that holds rows, with a clear error, first.** A statement that would hold more than a set amount fails and changes nothing. The engine already has the paths for that: a write outside a transaction is rolled back on any error, and one inside a transaction is rolled back to its savepoint, so the transaction goes on. SQLite's refusal of a value as too big (`tooBig` in `internal/core/tx.go`) is a limit of this kind already: it fails the statement, and the transaction goes on.

## Spooling reads

Markus agreed on 2026-12-20 that a read may write temporary files, that they belong in the cache's directory, and that a read's spool has a limit. See [the research on spooling reads](../research/spooling-reads-2026-12-20.md).

- **Agreed with Markus on 2026-12-20 and built. A read may write temporary files, and every temporary file lives in the cache's directory.** Even a sort that spills needs no writable system temporary directory. The [cgo binding](../../internal/sqlite/README.md#layout) gives each cache connection its own VFS. On Unix, after setting up the cache, `Open` removes empty temporary files left by a crash without locking the directory.

- **Built for `order by` an aggregate.** The engine computes the groups in Go. A [private temporary SQLite database](../../internal/core/README.md#a-read-spool) orders the groups that pass `having`, even in a read-only transaction. With `limit N`, its one B-tree keeps only the leading N groups seen so far. The pager can spill to a file beside the cache. In the browser the spool stays in memory. See [step 6 of aggregates](aggregates.md#step-6).

- **Built for `order by` an expression alias on 2026-12-22.** In `select k, v + 1 as n from t order by n, k limit 3`, the engine computes `n` for every passing row before giving the first result. The spool keeps only the leading three rows seen so far. Without a limit, rows that tie come in the order of the primary key, even on a secondary index scan. The statement reports the retained rows and bytes in `statement.spool_rows` and `statement.spool_bytes`. Rows of up to 1 MiB stay in Go, since opening the temporary database costs more than a small sort. The limit on the statement's bytes counts them all the same. The sorts that group rows or rank groups still open the database at once, and can adopt the buffer through `core.DB.NewBufferedReadSpool`. See [the select list](../../internal/engine/README.md#the-select-list).

## Spooling the rows of `returning`

**Agreed with Markus on 2026-11-24 and built on 2026-12-22.** Through `Query`, the [engine](../../internal/engine/README.md#returning) spools the requested columns of each change in a [private temporary database](../../internal/core/README.md#a-read-spool). Up to 64 KiB of rows stay in Go memory, and the database is opened only for a larger result, because opening one for a single row nearly doubled the time of the statement in a transaction. SQLite keeps up to about 2,000 KiB in memory and can spill the rest beside the cache. The engine reads the rows in [the order of the changes](row-order.md#the-rows-of-returning-2026-12-30). `Exec` drops the rows and opens no spool for them.

The separate connection lets the writer roll back a statement that exceeds the limit. It also lets a caller read committed rows after the write transaction ends. The spool closes when the rows end, even if the caller reads none.

## One limit on spools and SQLite's temporary files

**Agreed with Markus on 2026-12-21 and built.** Each statement and its subqueries share [one limit](../../internal/core/README.md#temporary-space-per-statement) on readers and on the writer. Setting `s4ql.Options.SpoolLimit` to zero selects the default of 1 GiB.

- SQLite's sorter files and transient tables and indexes count their current sizes. Truncating or closing a file frees space for the rest of the statement.
- Read and `returning` spools count the bytes of the rows, including keys and insertion numbers. Evicting a row frees its share. Closing a scalar subquery's spool leaves its bytes in the count. SQLite's page overhead can make the spool file larger.

Exceeding the limit fails just the statement with `s4ql.ErrSpoolLimit`. Earlier writes in the transaction stand. A real disk failure, including a full disk, stops the instance. The limit exempts transaction state, rollback, and replay of committed changes.

## Open

- **Before enabling SQLite sorter threads, move the temporary file refusal marker to the statement.** Any failing step clears the connection's marker. With a background sorter, another statement could clear it before the statement that hit the limit sees it. Keep `SQLITE_DEFAULT_WORKER_THREADS` at zero and avoid `pragma threads` outside tests until then.
- **The writer's transaction state on disk has no bound beyond the size of the transaction, which has no limit of its own.** The writer keeps key sets and the keys it touched in SQLite's TEMP database. Even rolling back a statement can require more space there. In [the rollback experiment](../diary/2026-12-21-sorter-limit.md#step-1-check-what-happens-when-the-writer-reaches-the-limit), refusing a write to that database made SQLite roll back the whole transaction, losing earlier writes and the tracking tables while the core still held its bookkeeping. How can we bound this space and still guarantee rollback?
- The size and form of the memory limit for operators that hold rows in Go.
- **Open, from Markus on 2026-11-30: refuse statements whose order is unspecified.** Markus: "I think we should spend more energy designing for cases with explicit order. A radical design idea we could consider: don't allow no order at all in statements (might be too cumbersome in practice though)." The lead's first take: an `order by` on every `select` is a burden where order means nothing (one row by its key, `count(*)`, an aggregate without groups), and a narrower form refuses only where an unspecified order decides the result: a `limit` without `order by`, and a scalar subquery that can find several rows. All three parts that were agreed of it were built on 2026-11-30: a `limit` without `order by` refused and a total order under a `limit`, see [limit-order.md](limit-order.md), and a subquery used as one value that fails when it finds more than one row, see [subquery-rows.md](subquery-rows.md).
