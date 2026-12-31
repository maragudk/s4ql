# s4ql

> [!WARNING]
> This project is currently an experiment. It is not ready for use, and anything in it may change.

[![Docs](https://pkg.go.dev/badge/maragu.dev/s4ql)](https://pkg.go.dev/maragu.dev/s4ql)
[![CI](https://github.com/maragudk/s4ql/actions/workflows/ci.yml/badge.svg)](https://github.com/maragudk/s4ql/actions/workflows/ci.yml)

s4ql ("simple storage service + structured query language") is an embedded SQL database engine for Go, in the spirit of SQLite, but with all data stored in S3. It is ACID per database, speaks a strict subset of SQLite's SQL, and serves reads from a local SQLite cache that can be rebuilt from S3 at any time.

What has been agreed is in [docs/spec.md](docs/spec.md), and the supported SQL is in [docs/roadmap.md](docs/roadmap.md).

Made with ✨sparkles✨ by [maragu](https://www.maragu.dev/): independent software consulting for cloud-native Go apps & AI engineering.

[Contact me at markus@maragu.dk](mailto:markus@maragu.dk) for consulting work, or perhaps an invoice to support this project?

## Status

As of 2026-12-31:

- **Works now,** through `database/sql`, with the package `maragu.dev/s4ql` as the driver:
  - `create table` and `drop table` of a strict table with a primary key of one or more columns, and a `default` on a column that is a literal or an expression in parentheses, computed for each row: literals, arithmetic, the functions of text and numbers, `cast`, the current time, and `randomblob`.
  - The column types `int`, `integer`, `real`, `text`, and `blob`. A value must have the exact type of its column. A `real` column stores no negative zero (`ErrNegativeZero`), and a statement fails where the choice between a computed `0.0` and `-0.0` would show (`ErrOpenZero`).
  - Columns that are `not null`, and columns that take null.
  - `unique` constraints on one or more columns, and unique indexes. An `update` checks each row as it changes it, in s4ql's own order of rows.
  - Foreign keys, of one or more columns, to another table or to the same one, always enforced when a statement ends, with `on delete no action`, `on delete cascade`, `on delete set null`, and `on update cascade`.
  - `insert` of one or more rows, with literals, arguments, and expressions, and of the rows of a `select`, also with a `with` before it, with or without a list of columns. A column that the list leaves out gets its default.
  - `select` of named columns, `*`, and expressions, each with an optional `as` alias, with a `where` of comparisons, of `is null` and `is not null`, of `in` and `not in` of a list or of a subquery, of `like` and `not like` with an optional `escape`, and of `exists` and `not exists`, joined by `and` and `or`, with parentheses. A comparison, `is null`, `is not null`, `in`, `like`, and `exists (select ...)` may also be result columns. A comparison may have a value on either side, or on both. One that can return more than one row states their order. A `select` without `from` gives one row of values. A `select` from one table takes `count(*)`, `count(x)`, `count(distinct x)`, `min(x)`, `max(x)`, `sum(x)`, `total(x)`, and `avg(x)`, one or more, also inside expressions, with a `where`, and gives one row, or one row per group with `group by` on columns, expressions, aliases, and positions, alone or beside plain columns, and `having`, with `order by` and `limit` over the groups, where `order by` may name an aggregate, its alias or position, or an expression over aggregates and grouping columns or expressions.
  - `coalesce`, `ifnull`, `nullif`, `iif`, and `case`, also in a default, in `values`, and in `returning`.
  - Inner and left joins of up to eight tables (`join`, `inner join`, `cross join`, `left [outer] join`, with `on`) in a top-level `select` and in the subquery of `in`, self-joins too, with aggregates, `order by`, and `limit`. Tables are read in the written order, and each after the first needs a key or index that the conditions pin (in a left join, those of `on`). Table aliases and qualified column names, also with one table.
  - `select distinct`, also over those joins.
  - A common table expression or a subquery in the `from` of a top-level `select`, alone or as a table of a join, several in one `with` too. It is not recursive, and a list of names is optional.
  - `union` and `union all` between up to 500 `select`s, also in a common table expression and in a subquery in `from`, with an `order by` and a `limit` of the whole. A column that is compared has one type in every `select`.
  - `count(*) over ()`, the number of rows before the `limit`, and `row_number() over ([partition by ...] order by ...)`, each as a result column of its own, also in a common table expression or a subquery in `from`. So `where rn = 1` around a numbered `select` gives the latest row of each group.
  - `order by` of one or more columns, aliases, or positions, each ascending or descending, and `limit` with a number or `?`, on `select`. A `select` that can return more than one row, and a `limit`, must give the same result every time: the `order by` leaves no two rows tied, by the primary keys, the unique constraints, and the `=` of the conditions. `order by random()` gives a random order.
  - Scalar subqueries, `exists`, and `in (select ...)` in the `where` of a `select`, an `update`, and a `delete`, and in the `on` of a join. A scalar subquery may also be a whole result column or a whole value in `set`, and fails when it finds more than one row. A subquery may be correlated, one level deep, and then runs once for each row that reaches it.
  - Arithmetic: `+`, `-`, `*`, `/`, and a unary `-` on integers and reals, in `values`, in the `set` of an `update`, in a `where`, and in `returning`. An overflow, a division by zero, and an infinite result are errors. A column may be compared with a column of the same type.
  - Text: `||`, `lower`, `upper`, `hex`, `length`, `octet_length`, `substr`, `replace`, `trim`, `ltrim`, `rtrim`, `instr`, `unicode`, and `char`, where arithmetic runs. There too: `abs`, `round`, `typeof`, `min` and `max` of two values or more, and `cast` to `int`, `integer`, `real`, `text`, or `blob`. A function takes only the types of its arguments.
  - The current time, read once for each statement: `current_timestamp`, `current_date`, `current_time`, and `strftime`, `date`, `time`, `datetime`, `unixepoch`, and `julianday` of `'now'`.
  - `randomblob` of the host's random bytes, which are new for each row and each call.
  - Upserts: `insert ... on conflict [(key)] do nothing` and `on conflict (key) do update set ... [where ...]`, on the primary key or other unique columns, with `excluded.<column>`, also in arithmetic and text.
  - `update` and `delete`, with or without that `where`. An update may change the primary key, and `RowsAffected` is what SQLite reports.
  - `returning` at the end of an `insert`, an `update`, and a `delete`, with column names, `*`, and expressions with an optional `as` alias, with its rows in the order the statement names, so `insert ... select ... returning` needs a total order. Outside a transaction, the statement commits before it gives its first row.
  - `alter table ... add column`, also `not null` and with a `default`. The rows that the table holds read the default, which is then a constant, and the commit lists none of them.
  - `alter table ... drop column`, of a column that no key, index, or constraint holds, and `rename column` and `rename to`.
  - Reading the names of tables and indexes from `sqlite_master`: `type`, `name`, and `tbl_name`.
  - JSON reads with `->` and `->>` by a literal path, a strict subset of SQLite's: `doc -> '$.a'`, `cast(doc ->> '$.a' as text)`, also `as integer` and `as real`, and `doc ->> '$.a' is [not] null`.
  - `create index`, `create unique index`, and `drop index`, on one or more columns, each ascending or descending. Fixed rules pick the key or index for a `where`, also for `in` of a list and an `or` of ranges. They read the end of a key for `max` and `min`, and an index alone when it holds every column read.
  - `if not exists` on `create table` and `create index`, and `if exists` on `drop table` and `drop index`.
  - Arguments for `?`, `?1`, `:name`, `@name`, and `$name`, by position or by name, directly and through prepared statements.
  - Transactions, also read-only ones.
  - Several statements in one `Exec`, run one after another. `Query` and `Prepare` take one.
  - Storage: a database is a log of commits in S3, with a local SQLite cache. One instance at a time holds a lease on it. Commits, recovery after a crash, and replay of the log work. With `Options.SnapshotCommits`, the lease holder writes snapshots, and an instance with an empty cache opens from one and the commits after it. Snapshots are off by default.
  - Observability: structured log events through `log/slog`, and, if the caller passes a tracer provider in the options, OpenTelemetry spans for statements, transactions, commits, the lease, and each request to S3.

  The SQL that s4ql runs and refuses is listed in [docs/dialect.md](docs/dialect.md).
- **How it is checked:** against SQLite with generated statements, in the engine and through `database/sql`, in a deterministic simulation with planted bugs, and with mutation testing and fuzzing. The storage is also tested against a real S3-compatible bucket in CI.
- **Not built:** the other actions of a foreign key, `not` of a condition, other functions, such as `quote`, and other operators, bare columns beside aggregates, and `distinct` in other aggregates, `offset`, `right` and `full join`, `using`, joins in parentheses, in scalar subqueries, and in `exists`, comma joins, `with recursive`, a common table expression or a subquery in `from` inside a subquery, `intersect` and `except`, `with` before an `update`, a `delete`, or an `insert` of `values`, snapshots on by default, and a statement while rows of the same transaction are open.
- **Next:** consolidation of what is built, and then snapshots on by default, which shortens the open of an empty cache. The rest, by area, is in the [roadmap](docs/roadmap.md#at-a-glance).

The roadmap by area, and the slices that were built with how each is checked, are in [docs/roadmap.md](docs/roadmap.md). What is open in detail is in [docs/todo.md](docs/todo.md).
