# A hunt for faults where the cursors, the kept plans, and the partial scans meet

Search of 2026-12-31, after the rounds that gave every query a cursor (#463, #472, #476), let a scan read only the columns that a statement names (#471, #477), kept what a statement resolved (#475), and fixed the choice of an access by rules (#465). It started from `main` at `c779123b`. The searches marked "both" ran again on the tree of `8b0592f2`, which #477 brought to `main` as `19fd36df` without a change, and both findings were confirmed at `19fd36df`.

No statement gave a wrong answer. There are two findings, one in the telemetry and one in the documentation.

Every statement ran through `database/sql` on an instance with an object store in memory, and in SQLite 3.55.0 through the repository's own binding, with the same clock and the same random bytes. The statements came from generators outside the repository that cross features at random. Rows were compared in their order, with their types and the bits of their reals, and errors with their code and message.

## Findings

| # | What | Class | How likely a caller meets it |
| --- | --- | --- | --- |
| 1 | A normal `Close` that cuts off a snapshot logs up to two events at Warn | wrong telemetry | only with snapshots turned on, by `SnapshotCommits`, and a close, as in a deploy, that comes while one is written |
| 2 | The package documentation says that a `-0.0` is stored with its sign | stale documentation | whoever reads it and writes a `-0.0` gets an error instead |

### 1. A close during a snapshot logs at Warn

```go
db, err := s4ql.Open(ctx, s4ql.Options{ /* ... */ SnapshotCommits: 3, Logger: logger})
db.Exec("create table t (k int primary key, s text) strict, without rowid")
for k := range 5 {
	db.Exec("insert into t values (?, 'x')", k)
}
db.Close() // while the snapshot is written
```

Whether the close meets the snapshot depends on timing. Of 100 instances that closed right after their last of 3 to 9 commits, 43 cut a snapshot off. They logged 50 events at Warn: 22 `store_request` with `operation=create` and `outcome=unknown`, for a part or the head of the snapshot, and 14 `store_request` with `operation=swap` and 14 `lease` with `lease.transition=renewed`, both with `outcome=unknown`, for the renewal that names the snapshot. The error of each is `context canceled`. SQLite has no counterpart.

The comment of `Options.Logger` says that a healthy instance logs its close at Info. `snapshots.md` puts a snapshot that a close cut off at Info "since an operator needs to do nothing", and the event `snapshot` follows that. The requests under it do not. From reading the code: `Close` cancels the context of the snapshot's task, `request.end` in `internal/store/s3store/telemetry.go` takes every unknown outcome for a failure, and the end of a renewal in `internal/core/lease.go` has the level Warn for every outcome but `renewed`. Neither asks whether the instance is closing, as the end of a snapshot in `internal/core/snapshot_task.go` does.

No data is at risk: each of the 100 databases opened again with all its rows, 66 of them from a snapshot. The cost is an alert on Warn that goes off for a routine restart.

### 2. The documentation of a negative zero

```sql
create table t (k int primary key, r real) strict, without rowid;
insert into t values (1, -0.0);
```

s4ql gives `s4ql: negative zero for the REAL column t.r`, which matches `ErrNegativeZero`, as the spec says since #467. SQLite stores the value. The section "Statements" of the package comment in `s4ql.go` still says: "A real that is -0.0 is stored, and given back, with its sign, as SQLite stores it." The comments of `ErrNegativeZero` and `ErrOpenZero` in `errors.go` are right.

## What was searched

The counts are of statements that were tried, with those that s4ql refused. "Both" means `c779123b` and the tree of `8b0592f2`; the counts give the two in that order.

| Idea | Tried | Commit |
| --- | --- | --- |
| Every feature at random in one series: joins, bodies, common table expressions that hide tables, compounds, groups, windows, subqueries, upserts, `returning`, foreign keys with cascades, all forms of `alter table`, dropped and created tables and indexes, and transactions. Old texts run again after each change of the schema and with arguments of other types, some rows are left early, and a second instance replays the log at the end | about 1,740,000 | `c779123b` |
| The same with names such as `"order"`, `"x.y"`, `rowid`, `excluded`, and `é`, numbered and named parameters, a snapshot every 5 commits, and reopenings with an empty or an older cache | about 2,380,000, and about 1,850,000 | both |
| The same over tables of 18 to 35 columns | 269,000, and 269,000 | both |
| One table of 31 columns or more, read and written by up to 60 sets of columns in a transaction that also adds columns. From #477 on, a transaction reads whole rows after 16 sets | 80,000, and 80,000 | both |
| The same over tables of more rows | 247,000 | `c779123b` |
| Up to 6 open rows on several connections, stepped in turn between writes, changes of the schema, early closes, and cancellations. Each must give the rows of the moment of its query | 709,000 queries with 1,624,000 rows, and 859,000 writes; then two runs of about 241,000 queries | both |
| Eight goroutines that run the same texts with other arguments while indexes come and go. A sixth of these at `c779123b` and all at `8b0592f2` ran under the race detector | 432,000, and 72,000 | both |
| Open rows in transactions with another statement beside them, a commit or a roll back under them, `returning` left early, read-only transactions, and contexts that end inside a write. Where the outcome of a commit was unknown, the tables had to be those before or after it | 3,600 series with 255,000 reads and 258,000 writes, and 400 with texts of up to 8,000 bytes; then 1,000 series | both |
| The choice of an access: conditions, `or`, `in`, orders, limits, extremes, groups, and joins over one table under up to four indexes of up to four columns | 3,640,000, and 730,000 | both |
| Dense foreign keys: references to the table itself and to unique columns, cascades, exchanged keys, upserts. Each table was read by its key and by each index after each write, and after a replay | 660,000 with 1,448,000 tables checked, and 165,000 with 365,000 | both |
| Both zeros computed in groups, orders, limits, bodies, windows, and joins | 2,911,000, of which 468,000 gave a `-0.0`, and 970,000 | both |
| Statements prepared once and run over changes of the schema and in transactions, texts of several statements, JSON, and `sqlite_master`, with a check of the event of each statement: one for each, with the number of rows that it gave, also of rows left early | 1,078,000, and 144,000 | both |
| Tables of 40,000 rows with `in` lists on both sides of the 16,384 values where a sorted list is read in another way | 12,000 with 8,100,000 rows, and 3,000 | both |

At the end of the runs with open rows, no goroutine, file, or connection was left over.

These differences came up and are recorded already:

- An `update` of unique or `not null` columns fails or succeeds by the order of its rows, which SQLite's planner may choose otherwise ([roadmap](../roadmap.md#order-of-rows-and-expressions)).
- A `sum`, `avg`, or `total` of integers overflows by the order of its rows.
- s4ql gives `circular reference` before `no such table`.
- s4ql gives `string or blob too big` for a value of a body that SQLite leaves out ([cte.md](../todo/cte.md)).
- s4ql refuses a window function over a row whose length random bytes decide ([aggregates.md](../todo/aggregates.md)).

## What the searches find

Four faults were planted in a copy of the engine, one at a time, and five of the programs ran for 60 to 200 series each. The numbers are of differences; a program stops after 10 to 20.

| Fault | Random series | Access | Foreign keys | Prepared |
| --- | --- | --- | --- | --- |
| A `min` over a key starts at its rows with `null` | 5 | 12 | 0 | 0 |
| An `update` takes the first column that an index holds for unchanged | 20 | 0 | 10 | 10 |
| A kept resolution does not look at the indexes again | 7 | 11 | 10 | 1 |
| The `*` of `returning` does not count as using every column | 20 | 0 | 10 | 0 |

The fifth program, that of open rows, had a fault of its own in these runs: one of its differences came without a planted fault, so its numbers are left out.

## What was not searched

- Crashes, lost leases, faults of the store or of the disk, and two instances that write in turn. The simulation covers these.
- A real bucket, and versions that read each other's logs.
- Values near the length limit, where the known differences hide others.
- Forms that s4ql refuses, except that it refuses them without an answer. Whether a refusal says something true was not judged.
