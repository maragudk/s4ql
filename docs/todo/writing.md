# Writing

What is agreed and not built about the statements that write, and what is open. The short statement is in [the roadmap](../roadmap.md#writing). The options behind the decisions are in [the feature map](../research/feature-map.md), core gap 4.

- **Agreed with Markus on 2026-11-24, built: upserts.** Markus chose option (b) of the feature map, `on conflict ... do update` and `do nothing` only: "b sounds like the least surprising right choice here."
  - An `insert` without a conflict clause fails on a key that exists and changes nothing, as it does today. That is SQLite's `abort`.
  - `insert ... on conflict (key) do nothing` and `insert ... on conflict (key) do update set ...` are built in the statement pass, the engine, and the driver.
  - `replace into` and the spellings `insert or abort`, `insert or fail`, `insert or rollback`, `insert or ignore`, and `insert or replace` stay rejected. A `replace` deletes the old row and inserts a new one, so a column that the statement does not name falls back to its default. A `do update` changes only the columns that its `set` names.
  - For the builder: the storage core already has an upsert, which inserts a row or replaces the row of its key, and `update` uses it (`conn.upsert` in `internal/core/cache.go`, `Tx.Upsert`).
  - glue's session store, scs, writes with `REPLACE INTO`. That is a known conflict of the milestone, listed in [the roadmap](../roadmap.md#milestones).
  - The piece of work has a file of its own, [upserts.md](upserts.md), with the decisions of each step. The statement pass, the engine, and the driver run both forms since 2026-11-26, with generated checks since 2026-12-03; mutation testing remains open.
- **Agreed with Markus on 2026-12-25, built: `insert ... select`.** On 2026-12-23 he was not sure that it is needed, and [several rows per `insert`](#several-rows-per-insert-2026-12-23) came first. The piece of work has a file of its own, [insert-select.md](insert-select.md).
- **Open since 2026-11-26: the order of a one-pass update where SQLite's planner chooses another access than the rules.** An update changes its rows in SQLite's order since 2026-11-26, which decides its error where its rows fail with different errors, but where SQLite's estimate of costs picks another access than the engine's rules, as for an update without WHERE on a table with an index, the orders differ. The rules, the decisions, and the question are in [update-order.md](update-order.md), the file of the piece of work.

## Several rows per insert, 2026-12-23

`insert into t (k, n) values (1, 10), (2, 20)` runs with everything that an `insert` of one row has: a list of columns or none, parameters, defaults and computed defaults, `on conflict (key) do nothing` and `do update`, and `returning`, in a transaction and outside one. The rule, which gives the order of the rows and of the errors, is in [the roadmap](../roadmap.md#order-of-rows-and-expressions). How the engine does it, and how it is checked, is in [the engine's README](../../internal/engine/README.md#inserts-of-several-rows). The commit format, the manifest, and the cache did not change.

### Decisions

- **s4ql refuses a value of another type in any row before it writes a row,** although an earlier row may break a constraint first: `insert into t (k, n) values (1, 4), (5, 'a')` is "not supported" also where the table has the key 1. Every refusal comes before anything is computed or written ([refusals.md](refusals.md)).
- **The rows of `returning` come in the order of the text or in its reverse,** drawn for each statement. That follows from [the spec](../spec.md)'s rule for rows without an `order by`, so there was no question for Markus.
- **The statement's event has the number of rows, how many `do update` changed, and the row that failed.** SQLite's error of a constraint names no row, and in a batch that is what an operator looks for. [The table of attributes](../../internal/engine/README.md#events) has the three.

### Refusals that name a rewrite

`insert or ignore`, `insert or replace`, `replace`, `insert or abort`, `insert or fail`, `insert or rollback`, `insert ... default values`, `values` as a statement, and `with` before an `insert` of `values`, an `update`, or a `delete` stay refused, and each message says what to write instead. The messages are in [the README of the statement pass](../../internal/sql/stmt/README.md#names-of-the-checks). `TestInsertAdvice` follows each and compares the outcome with what SQLite gives for the refused statement. Two rewrites do not always do the same, and their messages say so. With `t (k int primary key, n int not null default 7, s text default 'z')`, which holds `(1, 10, 'a')`:

- **`on conflict (k) do nothing` for `insert or ignore`** skips a row for its key only. `insert or ignore into t values (3, null, 'c'), (4, 40, 'd')` skips the first row and inserts the second in SQLite. The rewrite fails with `NOT NULL constraint failed: t.n`.
- **`on conflict (k) do update set ...` for `insert or replace` and `replace`** keeps the old value of a column that `set` does not name. `replace into t (k, n) values (1, 11)` gives `s` its default, `'z'`, and so does the rewrite with `set n = excluded.n, s = excluded.s`; without `s = excluded.s` it keeps `'a'`. A NULL for a `not null` column with a default differs even with every column set: `replace into t values (1, null, 'b')` stores the default 7 in SQLite, and the rewrite fails with `NOT NULL constraint failed: t.n`. In a table of the key alone, the rewrite is `do nothing`, which leaves the same rows but neither counts nor returns a row that was there. Beside an `on conflict` of its own, `or ignore`, `or replace`, and `replace` still decide for that NULL in SQLite, and the messages say so too.

### Cost and limits

- **Write a bulk insert with parameters.** Measured on 2026-12-23 on an M-series Mac under load, with the store in memory and rows of an integer key and a text of 100 bytes. The `insert` with parameters had from 1,000 to 16,000 rows. Every cost grows linearly with the number of rows.

  | Form | Bytes of commit for each row | Time for each row |
  | --- | --- | --- |
  | One `insert` with parameters | 119 | About 10 µs |
  | One `insert` with literals | 222 | Not recorded |
  | An `insert` for each row, in one transaction | 144 | About 20 µs |
  | An `insert` for each row, each a commit of its own | 224 | About 1 ms |

  Literals cost more because the annotation of the commit holds the text of the statement.
- **Rows and parameters.** s4ql sets no limit on the number of rows, as SQLite sets none. A statement takes at most 32,766 parameters, as in SQLite, so rows of two parameters end at 16,383.
- **Memory.** The rows of `returning` count against the statement's budget, `Options.SpoolLimit`. Above it the statement fails with `ErrSpoolLimit` and writes nothing. Without `returning`, an insert buffers no rows in a spool.
- **The commit object.** It may have 5 GiB, or less on a store that takes less. A larger batch fails with `ErrTooLarge` and writes nothing; split it over several transactions. `TestEngine_insertRows_limits` pins this limit and that of the budget.

### Known differences from SQLite

The first three need a value or a record near the length limit, 1,000,000,000 bytes, which the tests lower to 1,000.

- **A blob literal that is too long, in a row that meets a conflict.** With the key 1 in the table and more than 1,000 bytes in the blob, `insert into t values (2, x'00'), (1, x'...') on conflict (k) do nothing` gives `string or blob too big` in s4ql when the second row comes. SQLite skips that row and inserts the first, since it measures a blob literal only in the record of a row, and this row gets none. A string literal fails in both.
- **A record a little too long, in a row after the first.** SQLite measures the record of a row only where the buffer of an earlier record is too small for it, so it can store a later row that is a few bytes over the limit. s4ql always gives `string or blob too big`. The cause is that of the update of many rows in [sql-front-end.md](sql-front-end.md).
- **A row of `returning` that is too long.** SQLite measures the record of each row of `returning` and refuses the statement; s4ql measures none and gives the rows. This holds for an `insert` of one row too; [slice-14.md](slice-14.md) has the cause and the decision.
- **A syntax error after rows of different numbers of values.** `insert into t values (1, 2), (3), (4, 5) foo` gives `all VALUES must have the same number of terms` in SQLite, which counts the values as it parses, and `near "foo": syntax error` in s4ql. It is an instance of [the known gap](../../internal/sql/stmt/README.md#known-gaps) of an error before a syntax error.

### Open

- Mutation testing of the new code, in the workflow in CI.

## Expressions in returning, 2026-12-23

`insert into t (n) values (?) returning id, n + 1 as next` runs, and `returning` of an `insert`, an `update`, and a `delete` takes every expression that the select list of a one-table `select` takes. The rule, which says when a value is computed and which error comes first, is in [the roadmap](../roadmap.md#order-of-rows-and-expressions). How the engine does it, and how it is checked, is in [the engine's README](../../internal/engine/README.md#returning). The commit format, the manifest, and the cache did not change.

### Decisions

- **A subquery stays refused.** SQLite runs it for each row, between two changes of the statement, so its value depends on the order in which the rows change. This was decided before the step.
- **The parts that are computed before the first row are SQLite's,** and not those of `where` and `set`, where a constant with a call is computed before any row too. `delete from t where k = 99 returning lower(? || ?)` finds no row and gives no error, as in SQLite.
- **No new attribute in the telemetry.** The text of the statement and `statement.rows` say what `returning` did, and `statement.insert.failed_row` now also names the row whose `returning` failed.
- **Faults of other systems are planted as bugs.** SQLite gave a row of `returning` after a failed constraint in 2021 (its fix is a818ba2ed635b91e), PostgreSQL gave stale old values in `update ... returning` (bug #19536), and Spring Data R2DBC gave a row though the `where` of the upsert did not hold (#868). The [engine's README](../../internal/engine/README.md#how-it-is-tested) lists the thirteen bugs.

### Refusals that name a rewrite

The messages are in [the README of the statement pass](../../internal/sql/stmt/README.md#names-of-the-checks). The tests and the generated checks follow the advice.

| The form | What the message says to write |
| --- | --- |
| `returning (select count(*) from u)`, `exists (...)`, `k in (select ...)` | A `select` of its own after the statement, in the same transaction, and a column of the changed row as a `?`. |
| `returning t.*` | `*`. SQLite refuses it too. |
| `returning n + 1 next` | `as` before the alias. |
| `returning lower(n = 1)`, `n in (1) + 1`, `n > 1 and n < 5` | Each condition as a result column of its own, combined in the application. |
| `returning n = 1 or n = 2`, `not n` | Each condition as a result column of its own. |
| `returning date(created)`, `unixepoch('now', created)` | The column, with the value computed in the application. |

The other forms that a select list refuses are refused here with the same messages. `returning excluded.n` gives SQLite's `no such column: excluded.n`.

### Known differences from SQLite

The first four need a value or a record near the length limit.

- **`string or blob too big` in a transaction.** Where `s || s` of a later row is too long, `delete from t returning s || s` fails in both. SQLite rolls back the whole transaction and ends it, and s4ql changes nothing and keeps the transaction: Markus decided on 2026-12-25 that a statement that fails partway leaves nothing changed in its transaction. For `update t set n = 1 returning s || s` SQLite keeps the transaction too. [text-functions.md](text-functions.md) has the cause.
- **A row of `returning` that is too long** is given in s4ql and refused in SQLite, as for [inserts of several rows](#known-differences-from-sqlite). With two texts of 600 bytes under a limit of 1,000, `returning s, s` is one.
- **`in` computes every element.** `returning b in (b, randomblob(?))` with a length above the limit gives 1 in SQLite, which stops at the first equal element, and `string or blob too big` in s4ql, as in [a select](in-list.md). So does a text or a blob in the list that is within two bytes of the limit.
- **A literal longer than the limit** fails the statement in s4ql wherever it stands. In SQLite, one inside a constant with a call or a comparison with a column fails it only once a row is written, so `delete from t where k = 99 returning lower('...')` gives no row there.
- **A subquery run as the message says can give another value** than SQLite's own, where the statement changes several rows of the table that it reads. With two rows, `delete from t returning k, (select count(*) from t)` gives 1 and then 0 in SQLite. The `select` after the statement gives 0.
- **A real through `coalesce` and its like is refused in `returning`.** `insert into t values (1, 2) returning coalesce(r, null)` for a column `r real`, and the same with `ifnull`, `nullif`, `iif`, `case`, or `min` and `max` of several values, gives `REAL column as a value of CASE or of a function in RETURNING`, and the message names `r + 0.0` as the way to write it. SQLite's C interface hands out the integer 2 there for a real 2.0, though `typeof` of the same expression is `real`, and gives 2.0 for `r`, for `r + 0.0`, and in a `select`. Found by a search on 2026-12-24. It is `real-in-returning` in `stmttest.Differences`.
- **s4ql's own errors and refusals** are those of a select list: `returning s + 1` for a text `s` is refused, and a division by zero, an integer overflow, a real that is not finite, and a length of `randomblob` below 1 fail the statement, where SQLite gives NULL, a real, an infinity, and one byte.

### Open

- Mutation testing of the new code, in the workflow in CI.

## Expressions in values, 2026-12-23

`insert into t (id, created, name) values (?, unixepoch(), lower(?))` runs, with one row or several, with and without `on conflict`, and with `returning`. The rule is in [the roadmap](../roadmap.md#order-of-rows-and-expressions). How the engine does it is in `internal/engine/values.go`, and how it is checked in [the engine's README](../../internal/engine/README.md#expressions-in-values). The commit format, the manifest, and the cache did not change.

### Decisions

- **`values` takes what `set` takes, without a column.** Both go through one function of the statement pass, `setValue`, and one binding in the engine, so an expression that `set` gets later runs in `values` too. `TestEngine_valuesExpressions` sets and inserts 30 expressions into columns of four types, and requires the same value or the same message.
- **The type is checked before anything is computed,** in every row, as the refusals of several rows are. `insert into t (k, n) values (1, 1 / ?), (2, 'a' || 'b')` is refused for the text, and does not divide.
- **`null` from an expression is a value,** and the column's `default` does not replace it: `values (3, strftime('%Q'))` stores `null`, and fails with `NOT NULL constraint failed` where the column does not take it.
- **An insert with an expression checks as one that computes a default:** a value of another type is refused before `NOT NULL` is checked, also in an insert of one row.
- **With `returning`, the values that an insert of several rows computes count against `SpoolLimit`.** SQLite computes every row before it writes the first, and so does s4ql. The computed values are in a spool of their own, of the kind that holds the rows of `returning`: in memory up to 64 KiB, and then in a temporary database. Above the limit the statement fails with `ErrSpoolLimit` and writes nothing. The first row stays in Go and does not count. A computed value of a later row that `returning` gives counts twice, once in each spool. Without `returning`, the insert holds one computed row at a time.
- **A literal that is too long fails when the statement runs,** as in SQLite, so it sets the count of changes to 0, and a read-only transaction gives `attempt to write a readonly database` first. This was wrong for a literal on its own in `values`, `set`, and the `where` of a write, and is right there too now.
- **The log holds the values,** by the rule of 2026-11-26: the annotation has the text of the statement, and the rows are the changes. A replay computes nothing, reads no clock, and draws nothing.
- **Telemetry: no new attribute.** An error names the operator and the offset, and `statement.insert.failed_row` now also names the row whose expression failed. The first row of an insert with `do update` that fails while it is computed has none, as one whose default fails has none. `set` has no attribute for its expressions either.
- **The refusals.** The messages that named "a default or a parameter" for the time are gone. What each refusal in `values` adds is in [the README of the statement pass](../../internal/sql/stmt/README.md#what-a-refusal-in-values-adds), and `TestValuesAdvice` follows each.

### Known differences from SQLite

With `t (k int primary key, n int, s text, b blob)`:

- **An error where SQLite gives a quirk,** as in `set`: `values (1, 9223372036854775807 + 1)` is an integer overflow, where SQLite makes a real, and then fails with `cannot store REAL value in INT column t.n`; `values (1, 1 / ?)` with 0 is a division by zero, where SQLite stores `null`; and `randomblob(?)` with 0 or `null` is an error, where SQLite gives one byte. A real result that is not finite is an error too.
- **An overflow in a length.** `values (1, null, null, randomblob(9223372036854775807 + 1))` is an integer overflow, where SQLite gives `string or blob too big` for the real that it made.
- **A `null` whose expression has another type than its column** is refused, as in `set`: `insert into t (k, s) values (1, ? + 1)` with a nil argument is `an expression of type null for the column t.s of type TEXT`, where SQLite stores `null`.
- **Which of two errors comes first.** With a list of columns in another order than the table's, SQLite computes the values of a single row in the order of the table, and s4ql in that of the list: with a long text and the smallest integer, `insert into t (s, k) values (replace(?, 'a', 'bb'), abs(?))` fails with `integer overflow` in SQLite and `string or blob too big` in s4ql.
- **A refusal before SQLite's error of an earlier row,** as for several rows of literals: `values (1, 1), (2, 'a' || 'b')` is refused also where the table has the key 1.

The differences of several rows near the length limit, above, hold here too.

### Open

- Mutation testing of the new code, in the workflow in CI.
- The profile `valuesexprs` does not draw `case`, `coalesce`, `ifnull`, `nullif`, and `iif`, which run in `values` as in `set`. `TestEngine_valuesChoices` compares them with SQLite, by hand and in a search.
