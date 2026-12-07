2026-12-04. s4ql at f4f38076 (branch `default-functions`: `main` with the open pull requests #323 and #326, which make `default (expression)` with `strftime` and `randomblob` work), SQLite 3.54.1, Go 1.27.4. Read and run: goqite v0.4.0, maragu.dev/migrate v0.6.0, glue fc1c4e5 (2026-11-25), all from the module cache. The gap list of two days ago, made by reading, is [glue-on-s4ql-2026-12-02.md](glue-on-s4ql-2026-12-02.md).

# goqite, migrate, and glue on s4ql: a trial run

## Summary

- Every statement of goqite, migrate, and glue's own SQL ran through `database/sql` against s4ql (`s4ql.Open` on the fake S3 server of `internal/store/s3test`) and against mattn's SQLite, side by side: 47 texts as written or changed, and 8 probes.
- **No statement gave a different answer on s4ql than on SQLite.** Every difference is a refusal by s4ql.
- **goqite runs end to end on s4ql today with three changes to its SQL**, all three in goqite: its table `strict, without rowid`; its trigger left out and `updated = strftime(...)` set in Receive and Extend; and `, id` added to Receive's `order by`. With these, its whole flow (send with priorities and delays, receive, extend, delete, a timeout and a second receive, the maximum of receives) gave the same messages and the same tables on both sides at every step, and 8 concurrent receivers took 16 messages once each.
- goqite's own library, unchanged, on a `*sql.DB` of s4ql with the changed schema: Send, Extend, and Delete work; Receive is refused (`LIMIT under an ORDER BY that can tie`).
- **migrate runs end to end with one change**: its `create table if not exists migrations (version text not null)` needs `primary key` and `strict, without rowid`. That text is refused even when the table exists already, so a caller cannot work around it by creating the table first. With the change, Up, Up again, To, Down, Up after Down, and a failing migration gave the same versions and tables as SQLite.
- **glue's production SQL runs** (its migration with `strict, without rowid`, and Ping). Its tests do not: `count(*)` is the first refusal in 5 of their texts, and `union`, a subquery in `from`, `in (...)`, and `sqlite_master` follow.
- What s4ql still lacks for the three, in order: triggers (goqite's schema; a change in goqite avoids it), aggregates (`count(*)`, glue's tests only), `in (list)`, compound `select`, a subquery in `from`, and `where` without `from` (glue's tests only).
- One thing a goqite user would notice that the statements do not show: with `without rowid` and `, id`, messages of one priority sent in the same millisecond are received in random order, where goqite on SQLite as written gives them in the order sent (20 rounds of 20). This is the effect of s4ql's rules on goqite, and SQLite gives the same random order with the changed schema.
- Polling an empty queue writes nothing to S3; each send and each receive of a message writes two objects.

## How the trial ran

A scratch test package in `internal/sqlite/crosscheck/goqitetrial`, inside the crosscheck module because that module already links mattn's SQLite beside s4ql's own copy, run with `go test -modfile=<scratch go.mod>` that adds goqite v0.4.0 and migrate v0.6.0, so that no committed file changed. s4ql was opened with the public `s4ql.Open` on the fake S3 server, as an application opens it. SQLite was mattn's driver on a file, with glue's DSN (`?_journal=WAL&_timeout=5000&_fk=true&_txlock=immediate`). Both sides use the real clock and real random bytes. The appendix holds the test.

Each statement ran on a new database of each side, after a setup of the changed schema where it needs a table, through the call that its library uses (`Exec`, `QueryRow` in `BeginTx` with `LevelSerializable` as goqite and glue do, `BeginTx(nil)` as migrate does), with arguments of the Go types its library passes (`goqite.ID`, `[]byte`, `string`, `int`).

## Every statement

Results are given as "SQLite / s4ql". "ok" with rows means both sides gave the same columns and rows (ids and timestamps compared by shape). Where only one result is given, both sides gave it. Kind: **rule** means the change is one of s4ql's rules; **missing** means s4ql lacks the feature.

### goqite v0.4.0

| # | Source | As written | Result as written | Changed | Result after change | Kind |
| --- | --- | --- | --- | --- | --- | --- |
| G1 | schema_sqlite.sql:1-16, whole file in one `Exec` (as jobs/runner_test.go:220) | create table, trigger, index | ok / `s4ql: not supported: table without WITHOUT ROWID (at offset 418)` | `) strict, without rowid;`, trigger left out | ok | rule (table), missing (trigger) |
| G2 | schema_sqlite.sql:1-10 | `create table goqite (id text primary key default ('m_' \|\| lower(hex(randomblob(16)))), created ... default (strftime('%Y-%m-%dT%H:%M:%fZ')), ...) strict;` | ok / `not supported: table without WITHOUT ROWID` | `) strict, without rowid;` | ok. The expression defaults now work. | rule |
| G3 | schema_sqlite.sql:12-14 | `create trigger goqite_updated_timestamp after update on goqite begin update goqite set updated = strftime(...) where id = old.id; end;` | ok / `not supported: CREATE TRIGGER (at offset 0)` | left out; its effect goes into G6 and G7 | see G6', G7', and the check of `updated` below | missing |
| G4 | schema_sqlite.sql:16 | `create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created);` | ok | | | |
| G5 | goqite.go:131 Send, `QueryRow` in a transaction, `Scan(&id)` into `goqite.ID` | `insert into goqite (queue, body, timeout, priority) values (?, ?, ?, ?) returning id` | ok, one id of the shape `m_` and 32 hex digits | | | |
| G5n | the same, with a nil body (`goqite.Message{}`) | | `NOT NULL constraint failed: goqite.body` / `s4ql: not supported: argument 2 of type []byte, which is nil` | | Both fail. s4ql refuses a nil `[]byte` by its own rule. | rule |
| G5e | the same, with an empty non-nil body | | ok | | | |
| G6 | goqite.go:166-180 Receive, `QueryRow` in a transaction | `update goqite set timeout = ?, received = received + 1 where id = (select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created limit 1) returning id, body` | ok / `s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of goqite to the ORDER BY, such as its primary key id (at offset 227)` | `order by priority desc, created, id`, and `updated = strftime('%Y-%m-%dT%H:%M:%fZ')` added to `set` | ok | rule (`, id`), missing (trigger) |
| G6o | the same with only `, id` | | | | ok, but `updated` then stays as sent | rule |
| G7 | goqite.go:265 Extend | `update goqite set timeout = ? where queue = ? and id = ?` | ok, 1 row | `set timeout = ?, updated = strftime('%Y-%m-%dT%H:%M:%fZ')` | ok, 1 row | missing (trigger) |
| G8 | goqite.go:286 Delete | `delete from goqite where queue = ? and id = ?` | ok, 1 row | | | |
| G9 | internal/testing/sqlite.go:31 (test helper), `Scan` into bool | `select exists (select 1 from sqlite_master where type = 'table' and name = 'goqite')` | false / `s4ql: not supported: reserved table name (at offset 29)` | run the schema with `create table if not exists` and `create index if not exists` (P8) | ok | rule |
| G10-G15 | goqite_test.go:358-363 (benchmark), one of them two statements in one `Exec` | six `create index` texts | ok | | | |

The check of `updated` (TestUpdated): on a row with an old `updated`, goqite as written on SQLite (trigger), the changed Receive and Extend on SQLite, and the same on s4ql all set `updated` to the time of the statement.

### migrate v0.6.0

| # | Source | As written | Result as written | Changed | Result after change | Kind |
| --- | --- | --- | --- | --- | --- | --- |
| M1 | migrate.go:293, in `BeginTx(nil)` | `create table if not exists migrations (version text not null)` | ok / `s4ql: not supported: table without PRIMARY KEY (at offset 60)` | `create table if not exists migrations (version text not null primary key) strict, without rowid` | ok | rule |
| M1x | migrate.go:293 as written, when the changed table exists already | | ok / the same refusal | | | rule |
| M2 | migrate.go:298, `Scan` into bool | `select exists (select * from migrations)` | ok, `0` on an empty table, `true` after the insert | | | |
| M3 | migrate.go:303 | `insert into migrations values ('')` | ok, 1 row | | | |
| M4 | migrate.go:257, in the transaction of a migration | `update migrations set version = '1747220180'` | ok, 1 row | | | |
| M5 | migrate.go:314 | `select version from migrations` | ok, `""` | | | |

### glue fc1c4e5

| # | Source | As written | Result as written | Changed | Result after change | Kind |
| --- | --- | --- | --- | --- | --- | --- |
| L1 | sql/migrations/1747220180-migrations.up.sql | `create table glue (version text primary key); insert into glue (version) values ('1');` | ok / `s4ql: not supported: table without STRICT and WITHOUT ROWID (at offset 48)` | `) strict, without rowid;` | ok | rule |
| L2 | sql/migrations/1747220180-migrations.down.sql | `drop table glue;` | ok | | | |
| L3 | sql/helper.go:219 Ping: `Exec` in `BeginTx(LevelSerializable)` | `select 1` | ok | | | |
| L4 | sqlite/testdata/fixtures/users.sql (test) | `create table users (...) strict;` and two inserts | ok / `not supported: table without WITHOUT ROWID (at offset 67)` | `strict, without rowid` | ok | rule |
| L5 | sqlite/testdata/fixtures/products.sql (test) | `create table products (...) strict;` and two inserts with `10.50`, `20.00` | ok / `not supported: table without WITHOUT ROWID (at offset 91)` | `strict, without rowid` | ok | rule |
| L6 | sqlitetest/options_test.go:18 (also :32, :53) | `select count(*) from users` | 2 / `s4ql: not supported: function other than lower, hex, strftime, or randomblob (at offset 7)` | | | missing |
| L7 | sqlitetest/options_test.go:23 | `select name from users where id = 'user1'` | ok, "Emma" | | | |
| L8 | sqlitetest/options_test.go:37 (also :58) | `select count(*) from products` | 2 / the same refusal as L6 | | | missing |
| L9 | sqlitetest/options_test.go:42 | `select price from products where id = 'prod1'` | ok, 10.5 | | | |
| L10 | sqlitetest/options_test.go:67, helper_test.go:35 | `select version from glue` | ok, "1" | | | |
| L11 | sqlitetest/helper_test.go:31 | `select version from migrations` | ok | | | |
| L12 | sqlitetest/options_test.go:87 | `select count(*) from sqlite_master where type='table' and name='glue'` | 0 / the refusal of `count`; without it (P4) `s4ql: not supported: reserved table name (at offset 17)` | | | missing (count), rule (`sqlite_`) |
| L13 | sqlitetest/options_test.go:93 | `select 'test' as value` | ok, "test" | | | |
| L14 | sql/helper_test.go:21, 39, after `sqlx.In` | `select count(*) from (select 1 as day union select 2 union select 3) as festival where day in (?, ?)` | 2 / the refusal of `count` | | | missing |

sql/helper_test.go:31 `select 1 where 1 in (?)` with an empty slice never reaches the database: `sqlx.In` fails first.

### Probes: what stands behind the first refusal

| # | Text | SQLite / s4ql |
| --- | --- | --- |
| P1 | `select day from (select 1 as day) as festival` | ok / `not supported: subquery in FROM (at offset 16)` |
| P2 | `select 1 as day union select 2 union select 3` | ok / `not supported: compound SELECT (at offset 16)` |
| P3 | `select 1 where 1 in (?, ?)` | ok / `not supported: WHERE without FROM (at offset 9)` |
| P4 | `select name from sqlite_master where type='table' and name='glue'` | ok, no rows / `not supported: reserved table name (at offset 17)` |
| P5 | `select count(*) as n from users` | 2 / the refusal of `count` |
| P6 | `select exists (select 1 from goqite)`, `Scan` into bool | ok, false |
| P7 | `select name from users where id in (?, ?)` | ok, "Emma" / `not supported: IN (at offset 29)` |
| P8 | goqite's changed schema with `if not exists` on the table and the index, run twice | ok |

## The flows

### goqite, with the changed statements (TestGoqiteFlow)

A replica of goqite's Queue: the exact texts of G5, G6', G7', and G8, each in its own `BeginTx(LevelSerializable)` as goqite's `InTx` runs it, with goqite's arguments, run on both sides one after the other. goqite reads `time.Now()` in Go for the `timeout` it passes; the replica reads a clock of the test instead, which it moves forward, so that both sides get the same arguments and a timeout passes without waiting.

What was compared, after every step, on the whole table of each side:

- The received message (its label and body): equal on both sides at every receive.
- Each row's `queue`, `body`, `timeout` (as an offset from the test clock's start), `received`, and `priority`: equal on both sides at every step.
- `id`: each side's id differs, so each is mapped to the label that the send gave it. Every id has the shape `m_` and 32 lowercase hex digits.
- `created` and `updated`: each has the shape `YYYY-MM-DDTHH:MM:SS.sssZ`, lies within the run's real-clock bounds, and `created <= updated`. Their values differ between the sides, so they were not compared with each other. The sends were 3 ms apart, so that `created` orders them the same way on both sides.

The steps: send m1, m2 (priority 0), m3 (priority 5), m4 (delay 10 s); receive m3, then m1; extend m1 by 30 s; delete m3; receive m2; receive nothing (m4 delayed, m1 extended, m2 in its timeout); after 6 s receive m2 again (received 2); after 12 s receive m2 (received 3), then m4; after 72 s receive m1, m4, then nothing twice (m2 at the maximum of 3 receives); delete the rest. Both sides agreed at every step, and the tables were identical.

### Ties within a millisecond (TestGoqiteTies)

Three messages of one priority sent in one transaction, so that they usually share one `created`, then received until the queue is empty; 20 rounds.

- goqite as written on SQLite (rowid table, trigger): first, second, third in all 20 rounds.
- The changed schema and Receive on SQLite: all 6 orders appeared in the 20 rounds, because ties go by the random `id`.
- The changed schema and Receive on s4ql: all 6 orders appeared in the same way.

This is no fault of s4ql: the changed statements give the same kind of answer on both sides. It is a change in goqite's behaviour that its users would notice: on SQLite as written, the rowid of the index breaks ties in the order of insertion, which SQL does not promise but which a queue's users come to rely on. Under s4ql's rules a tie must be broken by a unique key, and goqite's only unique key is a random id. An order by insertion would need a key that grows, such as an id that starts with the time, or a sequence. That is a design question for goqite, and for Markus.

### goqite's own library on s4ql (TestGoqiteLibrary)

`goqite.New(goqite.NewOpts{DB: db, Name: "jobs"})` with `db` from `s4ql.Open`, after the changed schema:

- `SendAndGetID`: works, id `m_b70318a1...`.
- `Send(goqite.Message{})` (nil body): `s4ql: not supported: argument 2 of type []byte, which is nil`. SQLite fails too, with `NOT NULL constraint failed: goqite.body`.
- `Receive`: `s4ql: not supported: LIMIT under an ORDER BY that can tie; ...`.
- `Extend`, `Delete`: work.

### Concurrent receives (TestGoqiteConcurrentReceive)

16 messages, 8 goroutines that each receive with the changed Receive in its own serializable transaction until none is left, on one `*sql.DB` of s4ql: 16 distinct messages, each received once, no errors.

### migrate (TestMigrate)

- migrate v0.6.0 unchanged: `migrate.Up` fails on s4ql at its first statement: `error migrating up: error creating migrations table migrations: s4ql: not supported: table without PRIMARY KEY (at offset 60)`. With the changed table created first, it fails the same way, because `create table if not exists` is checked as text before s4ql looks for the table.
- A scratch copy of migrate with only line 293 changed (diff in the appendix), on both sides, with glue's migration and goqite's changed schema as two migrations: Up; Up again (nothing to do); To the first version (drops goqite); Down (drops glue, version `""`); Up after Down; Up with a third migration that fails on `UNIQUE constraint failed: glue.version`. After every step the error, the version in `migrations`, and the rows of `glue` and `goqite` (or `no such table`) were the same on both sides, and the failing migration's transaction rolled the version back on both.

### glue (TestGlue)

On both sides: the changed migrate with glue's changed migration, Ping (`select 1` with `Exec` in a serializable transaction), the two fixtures (changed), and the queries of its tests. All agree, except `select count(*) from users`, which s4ql refuses.

A detail that matched: `RowsAffected` of Ping's `select 1` after earlier writes on the connection is 1 on both sides, SQLite's count of the last change.

## What s4ql's driver meets in the three

Run:

- **A `*sql.DB` of s4ql is all that goqite and migrate need.** Both take a `*sql.DB` and never name a driver. goqite's `NewOpts.DB` and migrate's `Options.DB` took the `*sql.DB` of `s4ql.Open` without change.
- **Transactions.** goqite and glue begin every transaction with `LevelSerializable`, migrate with `nil` options. s4ql accepts both. migrate runs `update migrations ...` and then the migration's DDL in one transaction, which works.
- **Errors.** goqite and glue check only `sql.ErrNoRows`, which s4ql's `QueryRow` gives for an update or a select without a row. migrate checks nothing. Nothing checks a SQLite error type, code, or message.
- **Arguments and scans.** `goqite.ID` (a named string) passes as an argument and scans back. `[]byte`, `string`, and `int` pass. The `exists` result scans into a `bool`. A nil `[]byte` is refused by s4ql's rule, which only `goqite.Message{}` with no body reaches.
- **Pragmas.** None of the three sends a pragma.
- **The pool.** `s4ql.Open` bounded the pool to 15,360 connections on this machine (a quarter of the file descriptor limit). goqite and migrate set nothing; glue sets pool options only for PostgreSQL.
- **Writes to S3** (counted on the fake server): 10 receives of an empty queue, 10 Pings, and 10 updates that change no row wrote nothing; 10 sends and 10 receives of a message wrote 20 objects each, a commit object and the manifest per transaction. goqite's job runner polls every 100 ms by default, so an idle queue costs S3 nothing, and each job costs at least two commits (send, receive) plus one for its delete and one for each extend.
- **A second instance.** A second `s4ql.Open` of the same database while the first serves: its Ping failed at its 2 s deadline (`s4ql: context deadline exceeded`), and it served 3.0 s after the first closed, on the fake S3 server.

Inferred from reading, not run:

- **glue hard-codes the driver and the DSN.** sql/helper.go:94-99 calls `sqlx.ConnectContext(ctx, "sqlite3", path + "?_journal=WAL&_timeout=5000&_fk=true&_txlock=immediate")`. s4ql has no DSN: `s4ql.Register(name, options)` needs an empty one. glue would need to accept a `*sql.DB` (or options), wrap it with `sqlx.NewDb(db, "sqlite3")` so that `Rebind` keeps `?`, and leave the DSN's settings out: s4ql always checks foreign keys, has one writer that waits as long as the context allows, and has no journal mode.
- **glue's Connect bounds the open and the ping to 10 s.** s4ql's Ping waits until the instance holds the lease. After a clean close of the previous instance that took 3 s here. After a crash, the spec says a new instance waits at least one lease duration, 30 s by default, so glue's Connect would fail after a crash until the old lease runs out, and an application that exits on that error would restart in a loop until it does. During a deploy that starts the new instance before the old one stops, the new one waits for the old one's close.
- **Every transaction of goqite and glue is a write transaction.** None uses `ReadOnly`, and the driver's tests say that a write transaction of s4ql takes the place of the writer when it begins. So glue's Ping and goqite's empty receives wait behind any running write, and each other. On SQLite with `_txlock=immediate` the same holds, so this is no change for glue.
- **The latency of a receive** is that of two S3 writes on real S3. The fake server cannot show it.
- **glue's test helpers** (`sqlitetest`) open a SQLite file with mattn's driver, and goqite's (`internal/testing`) do the same and read `sqlite_master`. Tests of an application on s4ql would need a helper of their own that opens s4ql on a fake S3 server or a bucket. This trial shows that s4ql and mattn's SQLite can be linked into one binary.

## What s4ql still lacks

In the order of how much it blocks. None of them blocks goqite or migrate in production once they take the changes below.

1. **Triggers.** goqite schema_sqlite.sql:12-14 `create trigger goqite_updated_timestamp after update on goqite begin update goqite set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where id = old.id; end;` gives `s4ql: not supported: CREATE TRIGGER`. goqite's production schema as written cannot run without it. Setting `updated` in goqite's two updates avoids it, and gives the same rows (checked). The roadmap has triggers as deferred and undecided.
2. **Aggregates: `count(*)`.** `s4ql: not supported: function other than lower, hex, strftime, or randomblob`. 7 texts, all in glue's tests: sqlitetest/options_test.go:18, 32, 37, 53, 58, 87, and sql/helper_test.go:21 and 39. The roadmap has aggregates as next.
3. **`in` with a list.** `s4ql: not supported: IN`. glue sql/helper_test.go:21 and 39, through `sqlx.In`, which is glue's API for it (`Helper.In`, `Tx.In`), so an application of glue that uses `In` needs it in production.
4. **Compound `select` (`union`), a subquery in `from`, and `where` without `from`.** glue sql/helper_test.go:21 and 39 (`select count(*) from (select 1 as day union ...) as festival where day in (?)`), and :31 `select 1 where 1 in (?)` (which `sqlx.In` refuses before it is run). Tests only.

Not lacking any more, since the gap list of 2026-12-02: `default (expression)` with `||`, `lower`, `hex`, `randomblob`, and `strftime` (goqite's table), the select list with literals and aliases (`select 1`, `select 'test' as value`), and `exists` as a value (migrate).

## What goqite, migrate, and glue would have to change

goqite:

1. **Its table `strict, without rowid`** (schema_sqlite.sql:10, and its two copies in jobs/ and internal/testing/). s4ql supports only strict tables without rowid, with a primary key.
2. **`, id` in Receive's `order by`** (goqite.go:177): `order by priority desc, created, id`. s4ql refuses a `limit` under an `order by` that can tie, because which row it picks would be unspecified, and s4ql varies unspecified orders. The effect: messages of one priority sent in the same millisecond are received in random order instead of the order sent (measured; see "Ties"). If goqite wants order by insertion, it needs a key that grows.
3. **The trigger left out, and `updated = strftime('%Y-%m-%dT%H:%M:%fZ')` set in Receive (goqite.go:169-170) and Extend (goqite.go:265).** This is for a missing feature (triggers), not a rule. It can wait for triggers if s4ql decides to build them.
4. In its tests only: internal/testing/sqlite.go:31 reads `sqlite_master`, a reserved name that s4ql refuses by its rule. Running the schema with `create table if not exists` and `create index if not exists` does the same job and runs on both (P8).

migrate:

1. **Its migrations table with a primary key, strict, without rowid** (migrate.go:293): `create table if not exists <table> (version text not null primary key) strict, without rowid`. s4ql requires both, and refuses the text as written even when the table exists. With this one change, all of migrate's flows ran the same on both sides. migrate also serves PostgreSQL and MySQL (its go.mod requires their drivers), where `strict, without rowid` is a syntax error, so the text would have to differ by database, or migrate would need an option for it. It has neither today (read, not run).

glue:

1. **Its migration's table `strict, without rowid`** (sql/migrations/1747220180-migrations.up.sql). The rule as for goqite.
2. **Accept a `*sql.DB` (or the options of s4ql) instead of opening `sqlite3` with a DSN** (sql/helper.go:94-99). s4ql's driver has no DSN. Not a rule of SQL, but the only way to get s4ql's `*sql.DB`.
3. **Its Connect timeout of 10 s** would fail after a crash of the previous instance, while s4ql waits for the lease (inferred). glue could wait longer for s4ql, or s4ql's lease could be shorter for it.
4. In its tests: the fixtures `without rowid` (sqlite/testdata/fixtures/users.sql:1, products.sql:1), `sqlite_master` in sqlitetest/options_test.go:87 (reserved name), and a test helper that opens s4ql.
5. The `scs` session store, which glue replaces (`replace into` is refused by s4ql's rule; out of scope here).

## Appendix: running the trial again

1. Make a scratch module file in `/Volumes/990/s4ql/goqite-trial/`: copy `internal/sqlite/crosscheck/go.mod` and `go.sum` to `trial.mod` and `trial.sum`, make the `replace maragu.dev/s4ql => ../../..` an absolute path to the checkout, and from `internal/sqlite/crosscheck` run `go get -modfile=/Volumes/990/s4ql/goqite-trial/trial.mod maragu.dev/goqite@v0.4.0 maragu.dev/migrate@v0.6.0`.
2. Put the test below in `internal/sqlite/crosscheck/goqitetrial/trial_test.go`.
3. Copy `$GOMODCACHE/maragu.dev/migrate@v0.6.0/migrate.go` to `internal/sqlite/crosscheck/goqitetrial/migratechanged/migrate.go`, and change it as the diff below shows.
4. From `internal/sqlite/crosscheck`: `go test -modfile=/Volumes/990/s4ql/goqite-trial/trial.mod -count=1 -v ./goqitetrial/`. It takes about 6 s, 5 of them in TestUse's waits for the second instance. The lines that start with `STMT`, `FLOW`, `TIES`, `LIB`, `CONC`, `MIGRATE`, `GLUE`, `UPDATED`, and `USE` are the results.
5. Delete `goqitetrial/` afterwards: it must not be committed.

The change to migrate:

```diff
 // migrate.go:293
-		if _, err := tx.ExecContext(ctx, `create table if not exists `+m.table+` (version text not null)`); err != nil {
+		if _, err := tx.ExecContext(ctx, `create table if not exists `+m.table+` (version text not null primary key) strict, without rowid`); err != nil {
```

The test:

```go
// Package goqitetrial_test is a scratch trial, not committed: it runs the SQL of goqite v0.4.0,
// maragu.dev/migrate v0.6.0, and glue fc1c4e5 against s4ql (s4ql.Open on the fake S3 server) and
// against mattn's SQLite, side by side, and logs what each gives.
//
// Run from internal/sqlite/crosscheck with a scratch module file that adds goqite and migrate:
//
//	go test -modfile=/Volumes/990/s4ql/goqite-trial/trial.mod -count=1 -v ./goqitetrial/
package goqitetrial_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"maragu.dev/goqite"
	"maragu.dev/is"
	"maragu.dev/migrate"

	"maragu.dev/s4ql"
	migratechanged "maragu.dev/s4ql/internal/sqlite/crosscheck/goqitetrial/migratechanged"
	"maragu.dev/s4ql/internal/store/s3test"
)

// The texts of goqite v0.4.0, as written.
const (
	goqiteSchema = `create table goqite (
  id text primary key default ('m_' || lower(hex(randomblob(16)))),
  created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  updated text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  queue text not null,
  body blob not null,
  timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  received integer not null default 0,
  priority integer not null default 0
) strict;

create trigger goqite_updated_timestamp after update on goqite begin
  update goqite set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where id = old.id;
end;

create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created);`

	goqiteTable = `create table goqite (
  id text primary key default ('m_' || lower(hex(randomblob(16)))),
  created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  updated text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  queue text not null,
  body blob not null,
  timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  received integer not null default 0,
  priority integer not null default 0
) strict;`

	goqiteTrigger = `create trigger goqite_updated_timestamp after update on goqite begin
  update goqite set updated = strftime('%Y-%m-%dT%H:%M:%fZ') where id = old.id;
end;`

	goqiteIndex = `create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created);`

	goqiteSend = `insert into goqite (queue, body, timeout, priority) values (?, ?, ?, ?) returning id`

	goqiteReceive = `
			update goqite
			set
				timeout = ?,
				received = received + 1
			where id = (
				select id from goqite
				where
					queue = ? and
					? >= timeout and
					received < ?
				order by priority desc, created
				limit 1
			)
			returning id, body`

	goqiteExtend = `update goqite set timeout = ? where queue = ? and id = ?`
	goqiteDelete = `delete from goqite where queue = ? and id = ?`
	goqiteExists = `select exists (select 1 from sqlite_master where type = 'table' and name = 'goqite')`
)

// The texts of goqite changed by s4ql's rules.
const (
	goqiteTableChanged = `create table goqite (
  id text primary key default ('m_' || lower(hex(randomblob(16)))),
  created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  updated text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  queue text not null,
  body blob not null,
  timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  received integer not null default 0,
  priority integer not null default 0
) strict, without rowid;`

	goqiteSchemaChanged = goqiteTableChanged + "\n\n" + goqiteIndex

	goqiteReceiveChanged = `
			update goqite
			set
				timeout = ?,
				received = received + 1,
				updated = strftime('%Y-%m-%dT%H:%M:%fZ')
			where id = (
				select id from goqite
				where
					queue = ? and
					? >= timeout and
					received < ?
				order by priority desc, created, id
				limit 1
			)
			returning id, body`

	goqiteExtendChanged = `update goqite set timeout = ?, updated = strftime('%Y-%m-%dT%H:%M:%fZ') where queue = ? and id = ?`
)

// The texts of migrate v0.6.0, with the default table, as written and changed.
const (
	migrateCreate        = `create table if not exists migrations (version text not null)`
	migrateCreateChanged = `create table if not exists migrations (version text not null primary key) strict, without rowid`
	migrateExists        = `select exists (select * from migrations)`
	migrateInsert        = `insert into migrations values ('')`
	migrateUpdate        = `update migrations set version = '1747220180'`
	migrateSelect        = `select version from migrations`
)

// The texts of glue fc1c4e5, as written and changed.
const (
	glueUp            = "create table glue (\n  version text primary key\n);\n\ninsert into glue (version) values ('1');\n"
	glueUpChanged     = "create table glue (\n  version text primary key\n) strict, without rowid;\n\ninsert into glue (version) values ('1');\n"
	glueDown          = "drop table glue;\n"
	glueUsers         = "create table users (id text primary key, name text not null) strict;\ninsert into users (id, name) values ('user1', 'Emma');\ninsert into users (id, name) values ('user2', 'Liam');\n"
	glueUsersChanged  = "create table users (id text primary key, name text not null) strict, without rowid;\ninsert into users (id, name) values ('user1', 'Emma');\ninsert into users (id, name) values ('user2', 'Liam');\n"
	glueProducts      = "create table products (id text primary key, name text not null, price real not null) strict;\ninsert into products (id, name, price) values ('prod1', 'Widget A', 10.50);\ninsert into products (id, name, price) values ('prod2', 'Widget B', 20.00);\n"
	glueProductsChngd = "create table products (id text primary key, name text not null, price real not null) strict, without rowid;\ninsert into products (id, name, price) values ('prod1', 'Widget A', 10.50);\ninsert into products (id, name, price) values ('prod2', 'Widget B', 20.00);\n"
)

const rfc3339Milli = "2006-01-02T15:04:05.000Z07:00"

var idShape = regexp.MustCompile(`^m_[0-9a-f]{32}$`)

var timeShape = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)

type world struct {
	s3       *s3test.Server
	prefixes atomic.Int64
}

func newWorld(t *testing.T) *world {
	t.Helper()
	s3test.Isolate(t)
	return &world{s3: s3test.NewServer(t)}
}

// s4ql opens a new database of s4ql through [s4ql.Open], and waits until it serves.
func (w *world) s4ql(t *testing.T) *sql.DB {
	t.Helper()
	db, err := s4ql.Open(t.Context(), s4ql.Options{
		Bucket: "bucket", Prefix: fmt.Sprint("db", w.prefixes.Add(1)), Endpoint: w.s3.URL, Region: "us-east-1",
		AccessKeyID: "test", SecretAccessKey: "test", PathStyle: true, CacheDir: t.TempDir(), CloseTimeout: time.Minute,
	})
	is.NotError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	is.NotError(t, db.PingContext(t.Context()))
	return db
}

// sqlite opens a new database of mattn's SQLite in a file, as glue opens it.
func sqlite(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "app.db")+"?_journal=WAL&_timeout=5000&_fk=true&_txlock=immediate")
	is.NotError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type call string

const (
	callExec         call = "Exec"
	callQuery        call = "Query"
	callTxExec       call = "Exec in BeginTx(serializable)"
	callTxQueryRow   call = "QueryRow in BeginTx(serializable)"
	callNilTxExec    call = "Exec in BeginTx(nil)"
	callNilTxQuery   call = "QueryRow in BeginTx(nil)"
	callQueryRowBool call = "QueryRow, Scan into bool"
)

// outcome of src with args on db, through the call c: the rows, or the error.
func outcome(ctx context.Context, db *sql.DB, c call, src string, args ...any) string {
	switch c {
	case callExec:
		res, err := db.ExecContext(ctx, src, args...)
		if err != nil {
			return "error: " + err.Error()
		}
		n, err := res.RowsAffected()
		return fmt.Sprint("ok, affected ", n, " ", errText(err))
	case callQuery:
		return rowsOutcome(db.QueryContext(ctx, src, args...))
	case callQueryRowBool:
		var b bool
		if err := db.QueryRowContext(ctx, src, args...).Scan(&b); err != nil {
			return "error: " + err.Error()
		}
		return fmt.Sprint("ok, ", b)
	case callTxExec, callTxQueryRow, callNilTxExec, callNilTxQuery:
		var opts *sql.TxOptions
		if c == callTxExec || c == callTxQueryRow {
			opts = &sql.TxOptions{Isolation: sql.LevelSerializable}
		}
		tx, err := db.BeginTx(ctx, opts)
		if err != nil {
			return "begin error: " + err.Error()
		}
		var got string
		if c == callTxExec || c == callNilTxExec {
			res, err := tx.ExecContext(ctx, src, args...)
			if err != nil {
				got = "error: " + err.Error()
			} else {
				n, err := res.RowsAffected()
				got = fmt.Sprint("ok, affected ", n, " ", errText(err))
			}
		} else {
			got = rowsOutcome(tx.QueryContext(ctx, src, args...))
		}
		if strings.HasPrefix(got, "error") {
			return got + "; rollback: " + errText(tx.Rollback())
		}
		if err := tx.Commit(); err != nil {
			return got + "; commit error: " + err.Error()
		}
		return got
	}
	panic(c)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return "(" + err.Error() + ")"
}

func rowsOutcome(rows *sql.Rows, err error) string {
	if err != nil {
		return "error: " + err.Error()
	}
	var out []string
	cols, _ := rows.Columns()
	for rows.Next() {
		vs := make([]any, len(cols))
		ps := make([]any, len(cols))
		for i := range vs {
			ps[i] = &vs[i]
		}
		if err := rows.Scan(ps...); err != nil {
			_ = rows.Close()
			return "scan error: " + err.Error()
		}
		out = append(out, rowText(vs))
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "error: " + err.Error()
	}
	return fmt.Sprintf("ok, columns %v, rows %v", cols, out)
}

func rowText(vs []any) string {
	parts := make([]string, len(vs))
	for i, v := range vs {
		switch v := v.(type) {
		case []byte:
			parts[i] = fmt.Sprintf("blob(%q)", v)
		case string:
			if idShape.MatchString(v) {
				parts[i] = "<id>"
			} else if timeShape.MatchString(v) {
				parts[i] = "<time>"
			} else {
				parts[i] = fmt.Sprintf("%q", v)
			}
		default:
			parts[i] = fmt.Sprintf("%T(%v)", v, v)
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

type statementCase struct {
	id, source string
	setup      []string
	call       call
	src        string
	args       []any
}

func sendArgs() []any {
	return []any{"jobs", []byte("hello"), time.Now().UTC().Format(rfc3339Milli), 0}
}

func receiveArgs() []any {
	now := time.Now().UTC()
	return []any{now.Add(5 * time.Second).Format(rfc3339Milli), "jobs", now.Format(rfc3339Milli), 3}
}

// TestStatements runs each statement as written and as changed, on a new database of each side after
// its setup, and logs the outcome of each side.
func TestStatements(t *testing.T) {
	w := newWorld(t)
	withMessage := []string{goqiteSchemaChanged, "insert into goqite (id, queue, body, timeout) values ('m_00000000000000000000000000000001', 'jobs', x'68', '2000-01-01T00:00:00.000Z')"}
	extendArgs := []any{"2001-01-01T00:00:00.000Z", "jobs", goqite.ID("m_00000000000000000000000000000001")}
	migrations := []string{migrateCreateChanged, migrateInsert}
	cases := []statementCase{
		{"G1", "goqite schema_sqlite.sql:1-16 (whole file, one Exec, as jobs/runner_test.go:220)", nil, callExec, goqiteSchema, nil},
		{"G1'", "the same, changed: without rowid, trigger left out", nil, callExec, goqiteSchemaChanged, nil},
		{"G2", "goqite schema_sqlite.sql:1-10 create table", nil, callExec, goqiteTable, nil},
		{"G2'", "the same, changed: strict, without rowid", nil, callExec, goqiteTableChanged, nil},
		{"G3", "goqite schema_sqlite.sql:12-14 create trigger", []string{goqiteTableChanged}, callExec, goqiteTrigger, nil},
		{"G4", "goqite schema_sqlite.sql:16 create index", []string{goqiteTableChanged}, callExec, goqiteIndex, nil},
		{"G5", "goqite goqite.go:131 Send", []string{goqiteSchemaChanged}, callTxQueryRow, goqiteSend, sendArgs()},
		{"G5n", "goqite goqite.go:131 Send with a nil body (goqite.Message{})", []string{goqiteSchemaChanged}, callTxQueryRow, goqiteSend, []any{"jobs", []byte(nil), time.Now().UTC().Format(rfc3339Milli), 0}},
		{"G5e", "goqite goqite.go:131 Send with an empty, non-nil body", []string{goqiteSchemaChanged}, callTxQueryRow, goqiteSend, []any{"jobs", []byte{}, time.Now().UTC().Format(rfc3339Milli), 0}},
		{"G6", "goqite goqite.go:166-180 Receive", withMessage, callTxQueryRow, goqiteReceive, receiveArgs()},
		{"G6'", "the same, changed: `, id` in order by, `updated` set", withMessage, callTxQueryRow, goqiteReceiveChanged, receiveArgs()},
		{"G6o", "Receive with only `, id` added (trigger kept out of it)", withMessage, callTxQueryRow, strings.Replace(goqiteReceive, "created\n", "created, id\n", 1), receiveArgs()},
		{"G7", "goqite goqite.go:265 Extend", withMessage, callTxExec, goqiteExtend, extendArgs},
		{"G7'", "the same, changed: `updated` set", withMessage, callTxExec, goqiteExtendChanged, extendArgs},
		{"G8", "goqite goqite.go:286 Delete", withMessage, callTxExec, goqiteDelete, []any{"jobs", goqite.ID("m_00000000000000000000000000000001")}},
		{"G9", "goqite internal/testing/sqlite.go:31", nil, callQueryRowBool, goqiteExists, nil},
		{"G10", "goqite goqite_test.go:358", []string{goqiteTableChanged}, callExec, "create index goqite_created_idx on goqite (created);", nil},
		{"G11", "goqite goqite_test.go:359", []string{goqiteTableChanged}, callExec, "create index goqite_created_idx on goqite (created);create index goqite_queue_idx on goqite (queue);", nil},
		{"G12", "goqite goqite_test.go:360", []string{goqiteTableChanged}, callExec, "create index goqite_queue_created_idx on goqite (queue, created);", nil},
		{"G13", "goqite goqite_test.go:361", []string{goqiteTableChanged}, callExec, "create index goqite_queue_timeout_idx on goqite (queue, timeout);", nil},
		{"G14", "goqite goqite_test.go:362", []string{goqiteTableChanged}, callExec, "create index goqite_queue_created_timeout_idx on goqite (queue, created, timeout);", nil},
		{"G15", "goqite goqite_test.go:363", []string{goqiteTableChanged}, callExec, "create index goqite_queue_timeout_created_idx on goqite (queue, timeout, created);", nil},

		{"M1", "migrate.go:293 create table", nil, callNilTxExec, migrateCreate, nil},
		{"M1'", "the same, changed: primary key, strict, without rowid", nil, callNilTxExec, migrateCreateChanged, nil},
		{"M1x", "migrate.go:293 as written, when the changed table exists already", []string{migrateCreateChanged}, callNilTxExec, migrateCreate, nil},
		{"M2", "migrate.go:298 exists, empty table", []string{migrateCreateChanged}, callNilTxQuery, migrateExists, nil},
		{"M2b", "migrate.go:298 exists, Scan into bool as migrate does", []string{migrateCreateChanged, migrateInsert}, callQueryRowBool, migrateExists, nil},
		{"M3", "migrate.go:303 insert", []string{migrateCreateChanged}, callNilTxExec, migrateInsert, nil},
		{"M4", "migrate.go:257 update", migrations, callNilTxExec, migrateUpdate, nil},
		{"M5", "migrate.go:314 select", migrations, callQuery, migrateSelect, nil},

		{"L1", "glue sql/migrations/1747220180-migrations.up.sql", nil, callNilTxExec, glueUp, nil},
		{"L1'", "the same, changed: strict, without rowid", nil, callNilTxExec, glueUpChanged, nil},
		{"L2", "glue sql/migrations/1747220180-migrations.down.sql", []string{glueUpChanged}, callNilTxExec, glueDown, nil},
		{"L3", "glue sql/helper.go:219 Ping", nil, callTxExec, "select 1", nil},
		{"L4", "glue sqlite/testdata/fixtures/users.sql", nil, callExec, glueUsers, nil},
		{"L4'", "the same, changed: without rowid", nil, callExec, glueUsersChanged, nil},
		{"L5", "glue sqlite/testdata/fixtures/products.sql", nil, callExec, glueProducts, nil},
		{"L5'", "the same, changed: without rowid", nil, callExec, glueProductsChngd, nil},
		{"L6", "glue sqlitetest/options_test.go:18", []string{glueUsersChanged}, callQuery, "select count(*) from users", nil},
		{"L7", "glue sqlitetest/options_test.go:23", []string{glueUsersChanged}, callQuery, "select name from users where id = 'user1'", nil},
		{"L8", "glue sqlitetest/options_test.go:37", []string{glueProductsChngd}, callQuery, "select count(*) from products", nil},
		{"L9", "glue sqlitetest/options_test.go:42", []string{glueProductsChngd}, callQuery, "select price from products where id = 'prod1'", nil},
		{"L10", "glue sqlitetest/options_test.go:67", []string{glueUpChanged}, callQuery, "select version from glue", nil},
		{"L11", "glue sqlitetest/helper_test.go:31", migrations, callQuery, "select version from migrations", nil},
		{"L12", "glue sqlitetest/options_test.go:87", nil, callQuery, "select count(*) from sqlite_master where type='table' and name='glue'", nil},
		{"L13", "glue sqlitetest/options_test.go:93", nil, callQuery, "select 'test' as value", nil},
		{"L14", "glue sql/helper_test.go:21,39 after sqlx.In", nil, callQuery, "select count(*) from (select 1 as day union select 2 union select 3) as festival where day in (?, ?)", []any{1, 3}},
		{"P1", "probe of L14: a subquery in from", nil, callQuery, "select day from (select 1 as day) as festival", nil},
		{"P2", "probe of L14: union", nil, callQuery, "select 1 as day union select 2 union select 3", nil},
		{"P3", "probe of L14: in with a list", nil, callQuery, "select 1 where 1 in (?, ?)", []any{1, 3}},
		{"P4", "probe of L12: sqlite_master without count", nil, callQuery, "select name from sqlite_master where type='table' and name='glue'", nil},
		{"P5", "probe of L6: count(*) with no other column", []string{glueUsersChanged}, callQuery, "select count(*) as n from users", nil},
		{"P6", "probe of G9: exists of goqite", []string{goqiteTableChanged}, callQueryRowBool, "select exists (select 1 from goqite)", nil},
		{"P7", "probe of L14: in with a list, with from", []string{glueUsersChanged}, callQuery, "select name from users where id in (?, ?)", []any{"user1", "user3"}},
		{"P8", "probe of G9: goqite's test helper with if not exists in place of sqlite_master", []string{goqiteSchemaChanged}, callExec, strings.ReplaceAll(strings.ReplaceAll(goqiteSchemaChanged, "create table ", "create table if not exists "), "create index ", "create index if not exists "), nil},
	}
	for _, c := range cases {
		t.Run(c.id, func(t *testing.T) {
			var got []string
			for _, db := range []*sql.DB{sqlite(t), w.s4ql(t)} {
				for _, s := range c.setup {
					_, err := db.ExecContext(t.Context(), s)
					is.NotError(t, err, s)
				}
				got = append(got, outcome(t.Context(), db, c.call, c.src, c.args...))
			}
			t.Logf("\nSTMT %v | %v | %v\n  sqlite: %v\n  s4ql:   %v", c.id, c.source, c.call, got[0], got[1])
		})
	}
}

// pair is the two sides of a flow: mattn's SQLite and s4ql.
type pair struct {
	sides [2]*sql.DB
	names [2]string
}

func (w *world) pair(t *testing.T) *pair {
	t.Helper()
	return &pair{sides: [2]*sql.DB{sqlite(t), w.s4ql(t)}, names: [2]string{"sqlite", "s4ql"}}
}

// queue is a replica of goqite's Queue on both sides of a pair, which knows each message by a label
// that the test gives it, and its id on each side.
type queue struct {
	t          *testing.T
	p          *pair
	name       string
	maxReceive int
	timeout    time.Duration
	// now is the clock that goqite reads in Go, which the test moves.
	now    time.Time
	origin time.Time
	labels [2]map[string]string
	ids    [2]map[string]string
}

func newQueue(t *testing.T, p *pair) *queue {
	now := time.Now().UTC().Truncate(time.Millisecond)
	q := &queue{t: t, p: p, name: "jobs", maxReceive: 3, timeout: 5 * time.Second, now: now, origin: now}
	for i := range 2 {
		q.labels[i] = map[string]string{}
		q.ids[i] = map[string]string{}
	}
	return q
}

// inTx is goqite's internal/sql.InTx.
func inTx(ctx context.Context, db *sql.DB, cb func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return fmt.Errorf("cannot start tx: %w", err)
	}
	if err := cb(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

func (q *queue) send(label string, body string, delay time.Duration, priority int) {
	q.t.Helper()
	for i, db := range q.p.sides {
		var id goqite.ID
		err := inTx(q.t.Context(), db, func(tx *sql.Tx) error {
			return tx.QueryRowContext(q.t.Context(), goqiteSend, q.name, []byte(body), q.now.Add(delay).Format(rfc3339Milli), priority).Scan(&id)
		})
		is.NotError(q.t, err, q.p.names[i])
		is.True(q.t, idShape.MatchString(string(id)), fmt.Sprint("id shape: ", id))
		q.labels[i][string(id)] = label
		q.ids[i][label] = string(id)
	}
}

// receive on both sides, and require that both receive the same message.
func (q *queue) receive() string {
	q.t.Helper()
	var got [2]string
	for i, db := range q.p.sides {
		var id goqite.ID
		var body []byte
		err := inTx(q.t.Context(), db, func(tx *sql.Tx) error {
			return tx.QueryRowContext(q.t.Context(), goqiteReceiveChanged, q.now.Add(q.timeout).Format(rfc3339Milli), q.name, q.now.Format(rfc3339Milli), q.maxReceive).Scan(&id, &body)
		})
		switch {
		case errors.Is(err, sql.ErrNoRows):
			got[i] = "<none>"
		case err != nil:
			q.t.Fatalf("%v: receive: %v", q.p.names[i], err)
		default:
			got[i] = q.labels[i][string(id)] + ":" + string(body)
		}
	}
	is.Equal(q.t, got[0], got[1], "received")
	return got[1]
}

func (q *queue) extend(label string, delay time.Duration) {
	q.t.Helper()
	for i, db := range q.p.sides {
		is.NotError(q.t, inTx(q.t.Context(), db, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(q.t.Context(), goqiteExtendChanged, q.now.Add(delay).Format(rfc3339Milli), q.name, goqite.ID(q.ids[i][label]))
			return err
		}))
	}
}

func (q *queue) delete(label string) {
	q.t.Helper()
	for i, db := range q.p.sides {
		is.NotError(q.t, inTx(q.t.Context(), db, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(q.t.Context(), goqiteDelete, q.name, goqite.ID(q.ids[i][label]))
			return err
		}))
	}
}

// table of goqite on each side, with each id as its label, and created and updated checked for their
// shape, the bounds of the run, and their order, and left out; both sides must give the same table.
func (q *queue) table(step string, start time.Time) string {
	q.t.Helper()
	var got [2]string
	for i, db := range q.p.sides {
		rows, err := db.QueryContext(q.t.Context(), `select id, created, updated, queue, body, timeout, received, priority from goqite`)
		is.NotError(q.t, err)
		var lines []string
		for rows.Next() {
			var id, created, updated, queueName, timeout string
			var body []byte
			var received, priority int64
			is.NotError(q.t, rows.Scan(&id, &created, &updated, &queueName, &body, &timeout, &received, &priority))
			for _, ts := range []string{created, updated} {
				is.True(q.t, timeShape.MatchString(ts), ts)
				is.True(q.t, ts >= start.Add(-time.Millisecond).Format(rfc3339Milli) && ts <= time.Now().UTC().Format(rfc3339Milli), fmt.Sprint("in bounds: ", ts))
			}
			is.True(q.t, created <= updated, "created <= updated")
			lines = append(lines, fmt.Sprintf("%v queue=%v body=%q timeout=+%v received=%v priority=%v", q.labels[i][id], queueName, body, q.offset(timeout), received, priority))
		}
		is.NotError(q.t, errors.Join(rows.Err(), rows.Close()))
		slices.Sort(lines)
		got[i] = strings.Join(lines, "\n    ")
	}
	is.Equal(q.t, got[0], got[1], step)
	q.t.Logf("FLOW %v: both sides\n    %v", step, got[1])
	return got[1]
}

// offset of a timeout from the start of the queue's clock.
func (q *queue) offset(ts string) string {
	at, err := time.Parse(rfc3339Milli, ts)
	is.NotError(q.t, err)
	return fmt.Sprint(at.Sub(q.start()))
}

func (q *queue) start() time.Time {
	return q.origin
}

// TestGoqiteFlow runs goqite's flows with the changed statements on both sides, and compares the
// messages received and the tables after each step.
func TestGoqiteFlow(t *testing.T) {
	w := newWorld(t)
	p := w.pair(t)
	for _, db := range p.sides {
		_, err := db.ExecContext(t.Context(), goqiteSchemaChanged)
		is.NotError(t, err)
	}
	q := newQueue(t, p)
	start := time.Now().UTC()

	// Sends a millisecond apart at least, so that created orders them on both sides.
	q.send("m1", "one", 0, 0)
	time.Sleep(3 * time.Millisecond)
	q.send("m2", "two", 0, 0)
	time.Sleep(3 * time.Millisecond)
	q.send("m3", "three", 0, 5)
	time.Sleep(3 * time.Millisecond)
	q.send("m4", "four", 10*time.Second, 0)
	q.table("after four sends (m3 priority 5, m4 delayed 10s)", start)

	t.Logf("FLOW receive: %v", q.receive())
	t.Logf("FLOW receive: %v", q.receive())
	q.table("after two receives", start)

	q.extend("m1", 30*time.Second)
	q.table("after extend m1 by 30s", start)

	q.delete("m3")
	q.table("after delete m3", start)

	t.Logf("FLOW receive: %v", q.receive())
	t.Logf("FLOW receive (m4 delayed, m1 extended, m2 received): %v", q.receive())

	q.now = q.now.Add(6 * time.Second)
	t.Logf("FLOW receive after 6s (m2 timed out): %v", q.receive())
	q.table("after m2 received again", start)

	q.now = q.now.Add(6 * time.Second)
	t.Logf("FLOW receive after 12s (m4 due, m2 due again): %v", q.receive())
	t.Logf("FLOW receive: %v", q.receive())
	q.table("after m2 received a third time", start)

	q.now = q.now.Add(60 * time.Second)
	for range 4 {
		t.Logf("FLOW receive after 72s (m2 at max receive 3): %v", q.receive())
	}
	q.table("at the end", start)

	q.delete("m1")
	q.delete("m2")
	q.delete("m4")
	q.table("after deleting the rest", start)
}

// TestGoqiteTies sends two messages in one transaction, which may get one created, and receives
// them: as written on SQLite (rowid table), and changed on both sides.
func TestGoqiteTies(t *testing.T) {
	w := newWorld(t)
	original := sqlite(t)
	_, err := original.ExecContext(t.Context(), goqiteSchema)
	is.NotError(t, err)
	changed := w.pair(t)
	for _, db := range changed.sides {
		_, err := db.ExecContext(t.Context(), goqiteSchemaChanged)
		is.NotError(t, err)
	}
	for round := range 20 {
		var orders []string
		for _, db := range []*sql.DB{original, changed.sides[0], changed.sides[1]} {
			is.NotError(t, inTx(t.Context(), db, func(tx *sql.Tx) error {
				for _, body := range []string{"first", "second", "third"} {
					if _, err := tx.ExecContext(t.Context(), goqiteSend, "ties", []byte(body), "2000-01-01T00:00:00.000Z", 0); err != nil {
						return err
					}
				}
				return nil
			}))
			rows, err := db.QueryContext(t.Context(), "select created from goqite where queue = 'ties'")
			is.NotError(t, err)
			distinct := map[string]bool{}
			for rows.Next() {
				var c string
				is.NotError(t, rows.Scan(&c))
				distinct[c] = true
			}
			is.NotError(t, errors.Join(rows.Err(), rows.Close()))
			receive := goqiteReceiveChanged
			if db == original {
				receive = goqiteReceive
			}
			var order []string
			for {
				var id string
				var body []byte
				err := db.QueryRowContext(t.Context(), receive, "2100-01-01T00:00:00.000Z", "ties", "2001-01-01T00:00:00.000Z", 3).Scan(&id, &body)
				if errors.Is(err, sql.ErrNoRows) {
					break
				}
				is.NotError(t, err)
				order = append(order, string(body))
			}
			_, err = db.ExecContext(t.Context(), "delete from goqite where queue = 'ties'")
			is.NotError(t, err)
			orders = append(orders, fmt.Sprintf("%v (%v distinct created)", strings.Join(order, ","), len(distinct)))
		}
		t.Logf("TIES round %v: sqlite as written: %v | sqlite changed: %v | s4ql changed: %v", round, orders[0], orders[1], orders[2])
	}
}

// TestGoqiteLibrary runs goqite's own Queue, unchanged, on a *sql.DB of s4ql, with the changed schema.
func TestGoqiteLibrary(t *testing.T) {
	w := newWorld(t)
	db := w.s4ql(t)
	_, err := db.ExecContext(t.Context(), goqiteSchemaChanged)
	is.NotError(t, err)
	q := goqite.New(goqite.NewOpts{DB: db, Name: "jobs"})

	id, err := q.SendAndGetID(t.Context(), goqite.Message{Body: []byte("hello")})
	t.Logf("LIB SendAndGetID: id %q, err %v", id, err)
	err = q.Send(t.Context(), goqite.Message{})
	t.Logf("LIB Send with a nil body: err %v", err)
	m, err := q.Receive(t.Context())
	t.Logf("LIB Receive: message %v, err %v", m, err)
	err = q.Extend(t.Context(), id, time.Minute)
	t.Logf("LIB Extend: err %v", err)
	err = q.Delete(t.Context(), id)
	t.Logf("LIB Delete: err %v", err)
	t.Logf("LIB driver: %T, stats: %+v", db.Driver(), db.Stats())
}

// TestGoqiteConcurrentReceive runs the changed Receive from several goroutines at once on s4ql, and
// requires that no message is received twice.
func TestGoqiteConcurrentReceive(t *testing.T) {
	w := newWorld(t)
	db := w.s4ql(t)
	_, err := db.ExecContext(t.Context(), goqiteSchemaChanged)
	is.NotError(t, err)
	for i := range 16 {
		is.NotError(t, inTx(t.Context(), db, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), goqiteSend, "jobs", []byte(fmt.Sprint(i)), "2000-01-01T00:00:00.000Z", 0)
			return err
		}))
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var errs []error
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				var id string
				var body []byte
				err := inTx(t.Context(), db, func(tx *sql.Tx) error {
					return tx.QueryRowContext(t.Context(), goqiteReceiveChanged, "2100-01-01T00:00:00.000Z", "jobs", "2001-01-01T00:00:00.000Z", 3).Scan(&id, &body)
				})
				mu.Lock()
				if errors.Is(err, sql.ErrNoRows) {
					mu.Unlock()
					return
				}
				if err != nil {
					errs = append(errs, err)
					mu.Unlock()
					return
				}
				seen[string(body)]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	t.Logf("CONC received %v distinct of 16, errors %v", len(seen), errs)
	for b, n := range seen {
		is.Equal(t, 1, n, b)
	}
	is.Equal(t, 16, len(seen))
}

func migrationsFS(table string) fstest.MapFS {
	return fstest.MapFS{
		"1747220180-migrations.up.sql":   {Data: []byte(table)},
		"1747220180-migrations.down.sql": {Data: []byte(glueDown)},
		"1747220181-goqite.up.sql":       {Data: []byte(goqiteSchemaChanged)},
		"1747220181-goqite.down.sql":     {Data: []byte("drop table goqite;")},
	}
}

// TestMigrate runs migrate's own Up on both sides as written, and then the flows of the scratch copy
// of migrate with the changed create table: Up, To, Down, Up again, and a failing migration.
func TestMigrate(t *testing.T) {
	w := newWorld(t)

	t.Run("as written", func(t *testing.T) {
		p := w.pair(t)
		for i, db := range p.sides {
			err := migrate.Up(t.Context(), db, migrationsFS(glueUpChanged))
			t.Logf("MIGRATE as written, %v: Up: %v", p.names[i], err)
		}
	})

	t.Run("as written, with the changed migrations table created first", func(t *testing.T) {
		p := w.pair(t)
		for i, db := range p.sides {
			_, err := db.ExecContext(t.Context(), migrateCreateChanged)
			is.NotError(t, err)
			err = migrate.Up(t.Context(), db, migrationsFS(glueUpChanged))
			t.Logf("MIGRATE as written, table first, %v: Up: %v", p.names[i], err)
		}
	})

	state := func(db *sql.DB) string {
		return fmt.Sprintf("migrations %v | glue %v | goqite %v",
			outcome(t.Context(), db, callQuery, migrateSelect),
			outcome(t.Context(), db, callQuery, "select version from glue"),
			outcome(t.Context(), db, callQuery, "select queue from goqite"))
	}
	compare := func(t *testing.T, step string, p *pair, f func(db *sql.DB) error) {
		t.Helper()
		var got [2]string
		for i, db := range p.sides {
			got[i] = fmt.Sprintf("err %v; %v", f(db), state(db))
		}
		t.Logf("MIGRATE changed, %v\n  sqlite: %v\n  s4ql:   %v", step, got[0], got[1])
	}

	t.Run("changed", func(t *testing.T) {
		p := w.pair(t)
		fsys := migrationsFS(glueUpChanged)
		compare(t, "Up", p, func(db *sql.DB) error { return migratechanged.Up(t.Context(), db, fsys) })
		compare(t, "Up again (nothing to do)", p, func(db *sql.DB) error { return migratechanged.Up(t.Context(), db, fsys) })
		compare(t, "To 1747220180", p, func(db *sql.DB) error { return migratechanged.To(t.Context(), db, fsys, "1747220180-migrations") })
		compare(t, "Down", p, func(db *sql.DB) error { return migratechanged.Down(t.Context(), db, fsys) })
		compare(t, "Up after Down", p, func(db *sql.DB) error { return migratechanged.Up(t.Context(), db, fsys) })
		fsys["1747220182-bad.up.sql"] = &fstest.MapFile{Data: []byte("insert into glue (version) values ('1');")}
		compare(t, "Up with a failing third migration", p, func(db *sql.DB) error { return migratechanged.Up(t.Context(), db, fsys) })
	})
}

// TestGlue runs glue's flow on both sides: its migrations through the changed migrate, Ping, its
// fixtures (changed), and the queries of its tests.
func TestGlue(t *testing.T) {
	w := newWorld(t)
	p := w.pair(t)
	fsys := fstest.MapFS{
		"1747220180-migrations.up.sql":   {Data: []byte(glueUpChanged)},
		"1747220180-migrations.down.sql": {Data: []byte(glueDown)},
	}
	for i, db := range p.sides {
		is.NotError(t, migratechanged.Up(t.Context(), db, fsys))
		t.Logf("GLUE %v: Ping: %v", p.names[i], outcome(t.Context(), db, callTxExec, "select 1"))
		for _, f := range []string{glueUsersChanged, glueProductsChngd} {
			t.Logf("GLUE %v: fixture: %v", p.names[i], outcome(t.Context(), db, callExec, f))
		}
		var price float64
		is.NotError(t, db.QueryRowContext(t.Context(), "select price from products where id = 'prod1'").Scan(&price))
		var count int
		err := db.QueryRowContext(t.Context(), "select count(*) from users").Scan(&count)
		var name string
		is.NotError(t, db.QueryRowContext(t.Context(), "select name from users where id = 'user1'").Scan(&name))
		var value string
		errValue := db.QueryRowContext(t.Context(), "select 'test' as value").Scan(&value)
		var version string
		is.NotError(t, db.QueryRowContext(t.Context(), "select version from glue").Scan(&version))
		t.Logf("GLUE %v: price %v, count %v (%v), name %v, value %q (%v), glue version %q", p.names[i], price, count, err, name, value, errValue, version)
	}
}

// TestUpdated checks that the changed Receive and Extend set updated, as goqite's trigger does, and
// that the original trigger on SQLite sets the same.
func TestUpdated(t *testing.T) {
	w := newWorld(t)
	original := sqlite(t)
	_, err := original.ExecContext(t.Context(), goqiteSchema)
	is.NotError(t, err)
	p := w.pair(t)
	for _, db := range p.sides {
		_, err := db.ExecContext(t.Context(), goqiteSchemaChanged)
		is.NotError(t, err)
	}
	for i, db := range []*sql.DB{original, p.sides[0], p.sides[1]} {
		receive, extend := goqiteReceiveChanged, goqiteExtendChanged
		if db == original {
			receive, extend = goqiteReceive, goqiteExtend
		}
		_, err := db.ExecContext(t.Context(), "insert into goqite (id, created, updated, queue, body, timeout) values ('m_00000000000000000000000000000001', '2000-01-01T00:00:00.000Z', '2000-01-01T00:00:00.000Z', 'jobs', x'68', '2000-01-01T00:00:00.000Z')")
		is.NotError(t, err)
		start := time.Now().UTC().Add(-time.Millisecond).Format(rfc3339Milli)
		read := func() string {
			var updated string
			is.NotError(t, db.QueryRowContext(t.Context(), "select updated from goqite").Scan(&updated))
			return fmt.Sprint(updated >= start && timeShape.MatchString(updated), " ", updated)
		}
		t.Logf("UPDATED side %v: %v", i, outcome(t.Context(), db, callTxQueryRow, receive, "2001-01-01T00:00:00.000Z", "jobs", "2000-06-01T00:00:00.000Z", 3))
		afterReceive := read()
		_, err = db.ExecContext(t.Context(), "update goqite set updated = '2000-01-01T00:00:00.000Z'")
		is.NotError(t, err)
		t.Logf("UPDATED side %v: %v", i, outcome(t.Context(), db, callTxExec, extend, "2002-01-01T00:00:00.000Z", "jobs", "m_00000000000000000000000000000001"))
		t.Logf("UPDATED side %v (0 sqlite as written, 1 sqlite changed, 2 s4ql changed): after receive, updated now: %v; after extend: %v", i, afterReceive, read())
	}
}

// puts of the fake S3 server, summed over the keys under the prefix of a database.
func puts(w *world, prefix string) int {
	var n int
	for k, c := range w.s3.Requests() {
		if strings.HasPrefix(k, "PUT "+prefix+"/") {
			n += c
		}
	}
	return n
}

// TestUse counts the writes to S3 of goqite's empty receive, of its receive of a message, and of
// glue's Ping, and checks what a second instance of one database does while the first serves.
func TestUse(t *testing.T) {
	w := newWorld(t)
	db := w.s4ql(t)
	prefix := fmt.Sprint("db", w.prefixes.Load())
	_, err := db.ExecContext(t.Context(), goqiteSchemaChanged)
	is.NotError(t, err)
	receive := func() error {
		return inTx(t.Context(), db, func(tx *sql.Tx) error {
			var id string
			var body []byte
			err := tx.QueryRowContext(t.Context(), goqiteReceiveChanged, "2100-01-01T00:00:00.000Z", "jobs", "2001-01-01T00:00:00.000Z", 3).Scan(&id, &body)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		})
	}
	t.Logf("USE requests so far: %v", w.s3.Requests())
	before := puts(w, prefix)
	for range 10 {
		is.NotError(t, receive())
	}
	t.Logf("USE 10 empty receives: %v PUTs to S3", puts(w, prefix)-before)

	before = puts(w, prefix)
	for range 10 {
		is.NotError(t, inTx(t.Context(), db, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), "select 1")
			return err
		}))
	}
	t.Logf("USE 10 glue Pings (select 1 in a serializable transaction): %v PUTs to S3", puts(w, prefix)-before)

	before = puts(w, prefix)
	for range 10 {
		is.NotError(t, inTx(t.Context(), db, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(t.Context(), goqiteSend, "jobs", []byte("x"), "2000-01-01T00:00:00.000Z", 0)
			return err
		}))
	}
	t.Logf("USE 10 sends: %v PUTs to S3", puts(w, prefix)-before)
	before = puts(w, prefix)
	for range 10 {
		is.NotError(t, receive())
	}
	t.Logf("USE 10 receives of a message: %v PUTs to S3", puts(w, prefix)-before)

	before = puts(w, prefix)
	for range 10 {
		_, err := db.ExecContext(t.Context(), "update goqite set priority = 1 where queue = 'none'")
		is.NotError(t, err)
	}
	t.Logf("USE 10 updates outside a transaction that change no row: %v PUTs to S3", puts(w, prefix)-before)

	// A second instance of the same database, as a deploy or a restart beside the running one opens.
	second, err := s4ql.Open(t.Context(), s4ql.Options{
		Bucket: "bucket", Prefix: prefix, Endpoint: w.s3.URL, Region: "us-east-1",
		AccessKeyID: "test", SecretAccessKey: "test", PathStyle: true, CacheDir: t.TempDir(), CloseTimeout: time.Minute,
	})
	is.NotError(t, err)
	defer func() { _ = second.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	t.Logf("USE second instance, Ping within 2s while the first serves: %v", second.PingContext(ctx))
	started := time.Now()
	is.NotError(t, db.Close())
	is.NotError(t, second.PingContext(t.Context()))
	t.Logf("USE second instance serves %v after the first closed", time.Since(started).Round(time.Millisecond))
}
```
