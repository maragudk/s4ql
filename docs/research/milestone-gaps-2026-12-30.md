# What glue and goqite still miss on s4ql

Date: 2026-12-30. s4ql at 88ae8bc94, against SQLite 3.55.0 (mattn/go-sqlite3 v1.14.55). Read and run: goqite at e44408d, whose SQL for SQLite is that of its release v0.4.0, and glue at 2f0e98a, with maragu.dev/migrate v0.6.0 and scs sqlite3store `ab20b3feb5e9`, which glue runs its migrations and sessions on. It replaces the gap lists in [glue-on-s4ql.md](glue-on-s4ql.md) and [goqite-on-s4ql-2026-12-04.md](goqite-on-s4ql-2026-12-04.md).

## Answer

- Of 45 statements, 32 run as written, and s4ql refuses 13. No statement that ran gave another answer than SQLite.
- **No feature is needed in s4ql for the milestone.** Every refused statement has a change of its text that runs on s4ql and on SQLite.
- 11 of the 13 meet an agreed rule on tables or order. The others are `create trigger`, which is deferred, and `replace into`, which is rejected.
- With the changes below, the SQLite tests of goqite and glue pass on s4ql.

## Count

A statement is one SQL text that runs on SQLite, counted once however often it stands in the source. The texts for PostgreSQL are left out.

| Where | Statements | Run | Refused |
| --- | --- | --- | --- |
| goqite, the library and its schema | 7 | 4 | 3 |
| goqite, its tests, benchmarks, and examples | 8 | 7 | 1 |
| glue, its own | 4 | 3 | 1 |
| glue, through migrate | 5 | 3 | 2 |
| glue, through scs, with the two of its README's schema | 7 | 4 | 3 |
| glue, its tests | 14 | 11 | 3 |
| **All** | **45** | **32** | **13** |

goqite has 15, of which 11 run, and glue 30, of which 21 run. Outside tests and examples, 14 of 23 run.

## The gaps, by cause

The error texts leave out `s4ql: not supported: `.

### 1. A table that is not `strict, without rowid`: 6 statements

The rule: "Strict tables only" in the [spec](../spec.md), and the [roadmap](../roadmap.md) on schema, where Markus decided on 2026-11-24 that `strict, without rowid` with a primary key stays required.

| Statement | Error |
| --- | --- |
| goqite `schema_sqlite.sql:1`, `create table goqite (...) strict` | `table without WITHOUT ROWID (at offset 418)` |
| goqite `internal/examples/jobs/schema_sqlite.sql:1`, the same without `priority`, also in `examples/queue` and the README | `table without WITHOUT ROWID (at offset 379)` |
| glue `sql/migrations/1747220180-migrations.up.sql:1`, `create table glue (version text primary key)` | `table without STRICT and WITHOUT ROWID (at offset 48)` |
| scs `README.md:10`, `CREATE TABLE sessions (...)`, which the application writes | `table without STRICT and WITHOUT ROWID (at offset 88)` |
| glue `sqlite/testdata/fixtures/users.sql:1` (test) | `table without WITHOUT ROWID (at offset 67)` |
| glue `sqlite/testdata/fixtures/products.sql:1` (test) | `table without WITHOUT ROWID (at offset 91)` |

**Change to the statement:** end it with `strict, without rowid`.

### 2. A table without a primary key: 1 statement

migrate `migrate.go:293`, `create table if not exists migrations (version text not null)`: `table without PRIMARY KEY (at offset 60)`. The rule is that of cause 1.

**Change to the statement:** `(version text not null primary key) strict, without rowid`. migrate also serves PostgreSQL and MySQL, where `strict, without rowid` is a syntax error, so migrate needs an option or a text for each database.

### 3. A `select` of possibly several rows without `order by`: 3 statements

The rule: "A statement states the order of the rows it returns" in the spec, built on 2026-12-29 ([row-order.md](../todo/row-order.md)). The first and third ran on 2026-12-04, so these are new gaps. Each gives `SELECT of more than one row without ORDER BY (at offset 0)`.

| Statement | Change to the statement |
| --- | --- |
| migrate `migrate.go:314`, `select version from migrations`, which every `Up` and `Down` runs; also glue `sqlitetest/helper_test.go:31` | `order by version` |
| scs `sqlite3store.go:69`, `SELECT token, data FROM sessions WHERE julianday('now') < expiry` | `order by token` |
| glue `sqlitetest/helper_test.go:35` and `options_test.go:67`, `select version from glue` (test) | `order by version` |

The first and the third read a table that holds one row, but its schema does not say so. glue never calls the scs one.

### 4. A `limit` whose `order by` can tie: 1 statement

goqite `goqite.go:186-199`, Receive: `update goqite set ... where id = (select id from goqite where ... order by priority desc, created limit 1) returning id, body`. Error: `LIMIT under an ORDER BY that can tie (at offset 227)`. The rule: [limit-order.md](../todo/limit-order.md), and the roadmap on `limit`, which names this statement.

**Change to the statement:** `order by priority desc, created, id`. Its cost, measured on 2026-12-04: messages of one priority that are sent in one millisecond come in the order of their random ids, not in the order sent. An id that grows with time would keep it, which is goqite's design question.

### 5. `create trigger`: 1 statement

goqite `schema_sqlite.sql:12`, which sets `updated` after each update, with the same text in the examples: `CREATE TRIGGER (at offset 0)`. Triggers are undecided in the roadmap; Markus on 2026-11-24: "Let's defer triggers, not sure yet".

**Change to the statements:** leave the trigger out, and add `updated = strftime('%Y-%m-%dT%H:%M:%fZ')` to the `set` of Receive and of Extend (`goqite.go:286`), the only updates. Without that, both run and leave `updated` as it was sent, which SQLite with the trigger does not.

### 6. `replace into`: 1 statement, with a second gap behind it

scs `sqlite3store.go:52`, `REPLACE INTO sessions (token, data, expiry) VALUES ($1, $2, julianday($3))`: `REPLACE (at offset 0)`. The roadmap rejects it, agreed by Markus on 2026-11-24. Written as an upsert, it meets `time value other than 'now' (at offset 69)`, which [expressions.md](../todo/expressions.md) lists as open.

**Change to the statement:** `insert into sessions (token, data, expiry) values ($1, $2, $3) on conflict (token) do update set data = excluded.data, expiry = excluded.expiry`. It leaves the row that `replace` leaves, because it sets every column. The day number comes from Go: `(ms + 210866760000000) / 86400000.0` for a Unix time of `ms` milliseconds, which gave SQLite's value on the one time tried. scs is not Markus's, so glue needs a session store of its own in `sqlitestore`.

## Features that s4ql would have to build

None is required. These would let a statement run unchanged:

| Feature | Statements | Requirements agreed? |
| --- | --- | --- |
| Triggers (`after update`, with `old`) | 1 | No. Deferred in the roadmap. Agreed only: replay must not run them ([storage-formats.md](../todo/storage-formats.md)). |
| `replace into` | 1, only together with the next row | No. Rejected in the roadmap. |
| A time value other than `'now'` in the date functions | the same 1 | No. Listed as open in [expressions.md](../todo/expressions.md), which names grouping by day as its use. |

The other 11 meet agreed rules, with no missing feature behind them.

## No longer gaps since 2026-12-04

These run as written and give SQLite's answer: `count(*)`, `in` with a list, `union` in a subquery in `from`, `sqlite_master` by `type` and `name`, `$1` parameters, and `julianday('now')`.

## Beside the statements

- **glue opens the database itself.** `sql/helper.go:99` calls `sqlx.ConnectContext(ctx, "sqlite3", path)` with a DSN. It must take a `*sql.DB`, wrapped as `sqlx.NewDb(db, "sqlite3")`. The milestone needs this.
- **glue's `Connect` gives up after 10 s**, and an instance that starts after a crash waits at least one lease, 30 s by default. Read, not run.
- **A text with only a comment is refused**, `a text that holds no statement`, and SQLite accepts it. goqite's benchmark runs `-- no index` (`goqite_test.go:400`). It is not counted as a statement.
- **`select 1 where 1 in (?)`** (glue `sql/helper_test.go:31`) never reaches the database: `sqlx.In` refuses the empty slice.

## How it was run

1. Each statement ran on a new database of `s4ql.Open`, on the fake S3 server of `internal/store/s3test`, and on a new SQLite file with glue's DSN, in a serializable transaction, with arguments of the types that its library passes. Compared were the columns, the rows, the count of rows, and, after a write, the whole table. Generated ids and times were compared by shape. Every change above ran so too, and gave SQLite's answer.
2. Copies of goqite, migrate, and glue took the changes of causes 1 to 5 and opened s4ql. The tests of goqite (its package, `jobs`, and `http`) and of glue (`sql` and `sqlitetest`) passed on s4ql.

The programs are in `~/scratch/s4ql/milestone-gaps/`, not committed.

## What was not run

- The tests and statements for PostgreSQL. Two of goqite's tests mix both databases, and their PostgreSQL parts were taken out of the copy.
- `ExampleRunner_Start` in goqite's `jobs` opens SQLite itself, so it passed on SQLite, not on s4ql.
- scs as a library: its statements ran one by one.
- A real bucket.
