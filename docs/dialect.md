# The dialect

s4ql runs a part of SQLite's SQL. For a statement in that part it gives what SQLite 3.54.1 gives. It refuses any other before running it, with an error that matches `s4ql.ErrNotSupported` and says what to write instead. Errors of SQLite's own, such as a broken `UNIQUE` or a syntax error, stay SQLite's.

A refusal names the form, gives the advice in words, and, where it can, ends with the whole statement to write:

```text
s4ql: not supported: named parameter; write ? for it, and pass the values by position; write this statement, which gives the same rows, with the arguments in the order :email, :id:
update users set email = ? where id = ?
 (at offset 45)
```

- **Copy the statement between the line break and `(at offset N)`.** The offset is that of the refused form in your text.
- **Read what stands before the statement.** After "the same rows" come the conditions, as in "if no table of it has a column named true or false", and the order of the arguments. Without an order, the arguments stay as they are. Replace a placeholder such as `<primary key>`.
- **"It is refused in turn for" another form** means that the statement needs one more change, which the message gives next. A statement can also meet a new refusal when it runs, for a type, a join, or a `LIMIT`; follow that one too.
- **A message without a statement** gives its advice in words alone.

These habits avoid most refusals:

- Write `?` for every parameter, and pass the arguments by position.
- Create each table `STRICT, WITHOUT ROWID`, with a primary key.
- Give each value the exact type of its column. Nothing converts between integers, reals, and text but `CAST`.
- Write 1 and 0 for booleans, and compare them: `active = 1`.
- Write `AS` before the alias of a result column.
- Write `JOIN ... ON`, with a key or an index on the column that joins the later table.
- End the `ORDER BY` with the primary key wherever there is a `LIMIT`.
- Write `ON CONFLICT` for an upsert.

Each section below shows what runs, and then lists what is refused: the form, the advice, and an example as `refused` → `what to write`. In the name of a form, … stands for a part that comes from the statement. "Depends on the statement; here," precedes advice that the message fits to your statement. Where several statements replace one, run them in one transaction. The examples use the tables below, and a comment such as `-- with 5, 'u1'` gives the arguments of the statement after it.

## The tables of the examples

<!-- tables -->

```sql
create table users (id text primary key, name text not null, email text, active int not null, score real, avatar blob, created text not null, age int) strict, without rowid;
create table posts (id int primary key, user_id text not null, title text not null, views int not null, rating real, parent int) strict, without rowid;
create table tags (id int primary key, post_id int not null, tag text not null) strict, without rowid;
create table events (id int primary key, doc text not null) strict, without rowid;
create index posts_user on posts (user_id);
create index users_email on users (email);
```

<!-- end -->

## Statements

s4ql runs `SELECT`, also with `WITH` before it, `INSERT`, `UPDATE`, `DELETE`, `CREATE TABLE`, `CREATE INDEX`, `ALTER TABLE ... ADD COLUMN`, `DROP TABLE`, and `DROP INDEX`. `Exec` takes several statements, separated by semicolons, and hands them the arguments in order; `Query` and `Prepare` take one.

Transactions come from `database/sql`, not from SQL. A statement outside one is a transaction of its own. One write transaction runs at a time, and it can change tables as well as rows. Close the rows of a query before the next statement of its transaction.

```go
tx, err := db.BeginTx(ctx, nil) // &sql.TxOptions{ReadOnly: true} for several reads of one state
if err != nil {
	return err
}
defer tx.Rollback()
if _, err := tx.ExecContext(ctx, "update posts set views = views + 1 where id = ?", 1); err != nil {
	return err
}
return tx.Commit()
```

### Write instead

<!-- refused: Statements -->

- **BEGIN**: use a transaction of the driver: BeginTx, Commit, and Rollback of database/sql.
  `begin immediate`
- **COMMIT**: use a transaction of the driver: BeginTx, Commit, and Rollback of database/sql.
  `commit`
- **ROLLBACK**: use a transaction of the driver: BeginTx, Commit, and Rollback of database/sql.
  `rollback`
- **SAVEPOINT**: do the part that can fail in a transaction of its own, or check it with a SELECT before the write.
  `savepoint s`
- **RELEASE**: leave it out; s4ql has no savepoints.
  `release s`
- **second statement**: run each statement in a call of its own; a call of Exec without arguments takes several statements.
  `select 1; select 2` → `select 1` and `select 2`
- **EXPLAIN**: leave it out; the event of a statement in the log says which index it read.
  `explain select id from users`
- **EXPLAIN QUERY PLAN**: leave it out; the event of a statement in the log says which index it read.
  `explain query plan select id from users`
- **PRAGMA**: leave it out; s4ql has no settings in SQL, and the options of Open are its settings.
  `pragma journal_mode = wal`
- **VACUUM**: leave it out; there is no file to make smaller.
  `vacuum`
- **ANALYZE**: leave it out; s4ql plans without statistics.
  `analyze`
- **REINDEX**: leave it out, or drop the index and create it again.
  `reindex`
- **ATTACH**: open the other database with a DB of its own, and join its rows in the application.
  `attach ':memory:' as x`
- **DETACH**: leave it out; s4ql attaches no database.
  `detach x`
- **statement**: write a CREATE TABLE, CREATE INDEX, ALTER TABLE ADD COLUMN, DROP, SELECT, INSERT, UPDATE, or DELETE.
- **a text that holds no statement**: leave the call out.
- **PRAGMA value**: leave it out; s4ql has no settings in SQL, and the options of Open are its settings.
- **a statement that reads on a connection whose rows of an earlier query are open**: close the rows first, or read them all before the next statement.
- **a statement while the rows of a query of a transaction on its connection are open**, **a transaction that begins on a connection whose rows of an earlier query are open**, **LastInsertId, since no table has a rowid**: the message says what to write.
- **the isolation level …**: leave the level out of the options of BeginTx; every transaction is serializable.
- **a commit while the rows of a query of the transaction are read, so the transaction is rolled back and not committed**: close the rows before Commit.

<!-- end -->

## Tables and indexes

Every table is `STRICT, WITHOUT ROWID` and has a primary key of one or more columns. The types are `INT`, `INTEGER`, `REAL`, `TEXT`, and `BLOB`. A column can be `NOT NULL` and `UNIQUE`, and can have a `DEFAULT`: a literal, `CURRENT_TIMESTAMP`, or an expression in parentheses. Nothing numbers the rows, not even for `INTEGER PRIMARY KEY`, so give the key in each `INSERT` or by a `DEFAULT`.

A foreign key is `REFERENCES p (id)` on a column, or `FOREIGN KEY (a, b) REFERENCES p (x, y)` after the columns, with `ON DELETE CASCADE`, `ON DELETE SET NULL`, or neither. It is always enforced, at the end of each statement. It references the table itself or one that exists, by the columns of its primary key, of a `UNIQUE`, or of a unique index.

An index, unique or not, is on columns, each `ASC` or `DESC`. A column added to a table with rows takes only a literal as its default, and needs one other than `NULL` if it is `NOT NULL`. SQL cannot read the schema; use `IF NOT EXISTS` and `IF EXISTS`.

```sql
create table if not exists notes (
  id text primary key default (lower(hex(randomblob(16)))),
  user_id text not null,
  title text not null default '',
  done int not null default 0,
  price real,
  body blob,
  created text not null default current_timestamp,
  updated int not null default (unixepoch()),
  unique (user_id, title)
) strict, without rowid;
create table likes (user_id text, post_id int, primary key (user_id, post_id)) strict, without rowid;
create index if not exists posts_rank on posts (user_id, views desc);
create table follows (follower text references users (id) on delete cascade, followed text references users (id) on delete cascade, primary key (follower, followed)) strict, without rowid;
create unique index tags_unique on tags (post_id, tag);
alter table users add column plan text not null default 'free';
drop index if exists posts_rank;
drop table if exists likes;
```

### Write instead

<!-- refused: Tables and indexes -->

- **table without STRICT and WITHOUT ROWID**: add STRICT, WITHOUT ROWID after the parentheses, with a PRIMARY KEY and a type of STRICT for each column.
  `create table notes (id text primary key, body text)` → `create table notes (id text primary key, body text) strict, without rowid`
- **table without STRICT**: add STRICT, as in STRICT, WITHOUT ROWID after the parentheses.
  `create table notes (id text primary key, body text) without rowid` → `create table notes (id text primary key, body text) strict, without rowid`
- **table without WITHOUT ROWID**: add WITHOUT ROWID, as in STRICT, WITHOUT ROWID after the parentheses.
  `create table notes (id text primary key, body text) strict` → `create table notes (id text primary key, body text) strict, without rowid`
- **table without PRIMARY KEY**: give it a PRIMARY KEY, such as id TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(16)))).
  `create table notes (body text) strict` → `create table notes (id text primary key default (lower(hex(randomblob(16)))), body text) strict, without rowid`
- **AUTOINCREMENT**: leave it out, as nothing numbers the rows of a table without rowids; give the key in each INSERT, or make it id TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(16)))) and read it with RETURNING.
  `create table notes (id integer primary key autoincrement, body text) strict` → `create table notes (id text primary key default (lower(hex(randomblob(16)))), body text) strict, without rowid`
- **column type other than INT, INTEGER, REAL, TEXT, or BLOB**: write INT for a boolean and an integer of any size, TEXT for VARCHAR, a date, and a time, REAL for a FLOAT, and one of these for ANY.
  `create table notes (id int primary key, title varchar(255), done boolean) strict, without rowid` → `create table notes (id int primary key, title text, done int) strict, without rowid`
- **column without a type**: give it one of INT, INTEGER, REAL, TEXT, and BLOB.
  `create table notes (id primary key) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **CHECK**: leave it out, and check the value in the application before the write.
  `create table notes (id int primary key, n int check (n > 0)) strict, without rowid` → `create table notes (id int primary key, n int) strict, without rowid`
- **table constraint**: leave a CHECK out, and check the values in the application before the write; leave a name without a constraint out.
  `create table notes (id int primary key, n int, check (n > 0)) strict, without rowid` → `create table notes (id int primary key, n int) strict, without rowid`
- **REFERENCES without the columns of the parent**: depends on the statement; here, name them, as in REFERENCES p (id).
  `create table notes (id int primary key, u text references users) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **MATCH**: depends on the statement; here, leave it out, since it changes nothing.
  `create table notes (id int primary key, u text references users (id) match full) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **ON DELETE RESTRICT**: depends on the statement; here, write ON DELETE NO ACTION, which also refuses to delete a row that others reference, but looks for them at the end of the statement, so that a DELETE may take a row together with all that reference it.
  `create table notes (id int primary key, u text references users (id) on delete restrict) strict, without rowid` → `create table notes (id int primary key, u text references users (id) on delete no action) strict, without rowid`
- **ON DELETE SET DEFAULT**: depends on the statement; here, leave it out, and before the DELETE, in the same transaction, set the columns of the rows that reference the row to their defaults with an UPDATE.
  `create table notes (id int primary key, u text references users (id) on delete set default) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY**: depends on the statement; here, leave it out, since a row that others reference then stays too, unless the same DELETE takes all of them.
  `create table notes (id int primary key, u text not null references users (id) on delete set null) strict, without rowid` → `create table notes (id int primary key, u text not null references users (id)) strict, without rowid`
- **second ON DELETE of a FOREIGN KEY**: depends on the statement; here, write the last one alone, since it is the one that counts.
  `create table notes (id int primary key, u text references users (id) on delete set null on delete cascade) strict, without rowid` → `create table notes (id int primary key, u text references users (id) on delete cascade) strict, without rowid`
- **ON UPDATE …**: depends on the statement; here, leave it out, and to change a value that rows reference, in one transaction read the keys of those rows, set their columns to NULL, UPDATE the value, and set the columns to the new one, where a row that references itself may have a new key by then, and if other rows reference those columns, do the same for them first; where they are NOT NULL and no row references another column of the row, insert a copy of the row with the new value, and with other values in any other unique column, set the columns to the new value, delete the old row, and give the new one its other unique values.
  `create table notes (id int primary key, u text references users (id) on update cascade) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **ON INSERT of a FOREIGN KEY**: depends on the statement; here, leave it out, since it changes nothing.
  `create table notes (id int primary key, u text references users (id) on insert cascade) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **DEFERRABLE INITIALLY DEFERRED**: depends on the statement; here, leave it out, and in a transaction insert a row before those that reference it and delete it after them, and where two rows reference each other, insert both in one INSERT, or if they are of two tables, insert the first with NULL in its key, which must then take NULL, and set the key once the second is there.
  `create table notes (id int primary key, u text references users (id) deferrable initially deferred) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **DEFERRABLE without INITIALLY DEFERRED**: depends on the statement; here, leave it out, since it changes nothing.
  `create table notes (id int primary key, u text references users (id) deferrable) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **NOT DEFERRABLE**: depends on the statement; here, leave it out, since it changes nothing.
  `create table notes (id int primary key, u text references users (id) not deferrable) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **CONSTRAINT name of a FOREIGN KEY**: depends on the statement; here, leave it out, since a name changes nothing.
  `create table notes (id int primary key, u text constraint fk references users (id)) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **FOREIGN KEY to the table …, which does not exist**: the message says what to write.
  `create table notes (id int primary key, u text references people (id)) strict, without rowid` → `create table people (id text primary key) strict, without rowid` and `create table notes (id int primary key, u text references people (id)) strict, without rowid`
- **FOREIGN KEY to the column …, which the table … does not have**: the message says what to write.
  `create table notes (id int primary key, u text references users (key)) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **FOREIGN KEY from the column … of the type … to … of the type …**: the message says what to write.
  `create table notes (id int primary key, u int references users (id)) strict, without rowid` → `create table notes (id int primary key, u text references users (id)) strict, without rowid`
- **FOREIGN KEY to columns of the table … that are not unique together**: the message says what to write.
  `create table notes (id int primary key, n int references posts (views)) strict, without rowid` → `create table notes (id int primary key, p int references posts (id)) strict, without rowid`
- **CONSTRAINT name**: leave the name out.
  `create table notes (id int constraint pk primary key) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **NULL constraint**: leave it out; a column without NOT NULL takes NULL.
  `create table notes (id int primary key, s text null) strict, without rowid` → `create table notes (id int primary key, s text) strict, without rowid`
- **NULL or NOT NULL constraint**: write NOT NULL once, or leave it out.
  `create table notes (id int primary key, b int not null not null) strict, without rowid` → `create table notes (id int primary key, b int not null) strict, without rowid`
- **ASC or DESC**: leave it out of a PRIMARY KEY; an index can have it.
  `create table notes (id int primary key desc) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **generated column**: make it a column that each write sets, or compute it in each SELECT.
  `create table notes (id int primary key, b int as (id + 1)) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **CREATE TABLE AS**: create the table with its columns, read the rows, and insert them, in one transaction.
  `create table notes as select id from users` → `create table notes (id text primary key) strict, without rowid` and `select id from users`
- **CREATE TRIGGER**: do in each transaction that writes the table what the trigger would do.
  `create trigger tr after update on posts begin update posts set views = 0 where id = new.id; end`
- **CREATE VIEW**: write its SELECT in each statement, as a common table expression in WITH.
  `create view v as select id from users where active = 1`
- **CREATE VIRTUAL TABLE**: no table does what it does; search with LIKE, or outside the database.
  `create virtual table f using fts5(body)`
- **DROP …**: leave it out; s4ql has no triggers and views.
  `drop view if exists v`
- **TEMP**: leave it out, and drop the table when it is no longer needed, or keep the rows in the application.
  `create temp table notes (id int primary key) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **table option**: write STRICT, WITHOUT ROWID, each once.
  `create table notes (id int primary key) strict, strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **empty table option**: write STRICT, WITHOUT ROWID, with one comma between them.
  `create table notes (id int primary key) , strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **bare name IF after IF NOT EXISTS**: write the name in double quotes.
  `create table if not exists if (id int primary key) strict, without rowid` → `create table if not exists "if" (id int primary key) strict, without rowid`
- **reserved table name**: take a name for a table that begins neither with sqlite\_ nor with s4ql\_; the tables of SQLite's schema cannot be read, so use CREATE TABLE IF NOT EXISTS, and keep what is created in a table of your own.
  `select name from sqlite_schema where type = 'table'`
- **reserved index name**: take a name that begins neither with sqlite\_ nor with s4ql\_.
  `create index sqlite_i on posts (views)` → `create index posts_views on posts (views)`
- **name of a virtual table of SQLite**: take another name for a table; the schema cannot be read with SQL.
  `select name from pragma_table_list`
- **index on an expression**: make the value a column that each write sets, and index that.
  `create index i on users (lower(email))`
- **partial index**: leave WHERE out; an index of every row serves the same queries.
  `create index i on posts (views) where views > 0` → `create index i on posts (views)`
- **DEFAULT of another type than its column**: give a value of the column's type: 3.0 for 3 for a REAL, a number without quotes for an INT, a text in quotes for a TEXT, an argument of that type, or a CAST to it for an expression.
  `create table notes (id int primary key, price real not null default 0) strict, without rowid` → `create table notes (id int primary key, price real not null default 0.0) strict, without rowid`
- **name after DEFAULT**: write a text in single quotes.
  `create table notes (id int primary key, s text default active) strict, without rowid` → `create table notes (id int primary key, s text default 'active') strict, without rowid`
- **second DEFAULT**: write the last one alone.
  `create table notes (id int primary key, b int default 1 default 2) strict, without rowid` → `create table notes (id int primary key, b int default 2) strict, without rowid`
- **AND in a DEFAULT**: write the value that the condition gives, 1 or 0.
  `create table notes (id int primary key, b int default (1 and 1)) strict, without rowid` → `create table notes (id int primary key, b int default 1) strict, without rowid`
- **comparison in a DEFAULT**: write the value that the comparison gives, 1 or 0.
  `create table notes (id int primary key, b int default (1 = 1)) strict, without rowid` → `create table notes (id int primary key, b int default 1) strict, without rowid`
- **-> or ->> in a DEFAULT**: depends on the statement; here, leave the DEFAULT out, read the document in the application, and pass the value as a ? in each INSERT.
  `create table notes (id int primary key, a text default ('{}' -> '$.a')) strict, without rowid`
- **function of JSON in a DEFAULT**: depends on the statement; here, leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT.
  `create table notes (id int primary key, a text default (json_extract('{"a":1}', '$.a'))) strict, without rowid`
- **ALTER TABLE …**: depends on the statement; here, in one transaction, create the table under the new name, read all rows of the old one, insert them into the new one, drop the old one, and create its indexes on the new one, and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way, and if one references the table itself, insert all rows in one INSERT.
  `alter table users rename to people`
- **CONSTRAINT name of …**: depends on the statement; here, leave it out, since a name changes nothing.
  `create table notes (id int, constraint pk primary key (id)) strict, without rowid` → `create table notes (id int, primary key (id)) strict, without rowid`
- **DEFAULT of values of several types**: depends on the statement; here, write every one with the type of the column, such as 0.0 instead of 0 for a REAL column.
  `create table notes (id int primary key, r real default (coalesce(null, 1, 1.5))) strict, without rowid`
- **PRIMARY KEY on the columns of a UNIQUE**: depends on the statement; here, leave the UNIQUE out, since the key is unique.
  `create table notes (a int, unique (a), primary key (a)) strict, without rowid` → `create table notes (a int, primary key (a)) strict, without rowid`
- **UNIQUE INDEX on an expression**: depends on the statement; here, store the value of the expression in a column of its own, and make the unique index on that.
  `create unique index i on users (lower(email))`
- **partial UNIQUE INDEX**: depends on the statement; here, add a column that has the value where the WHERE holds and NULL elsewhere, and make the unique index on it, since NULLs are never equal.
  `create unique index i on users (email) where active = 1`
- **UNIQUE on …**: depends on the statement; here, leave it out, since the key is unique.
  `create table notes (id int primary key, unique (id)) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **column named twice in a …**: depends on the statement; here, name it once.
  `create table notes (id int primary key, a int, unique (a, a)) strict, without rowid` → `create table notes (id int primary key, a int, unique (a)) strict, without rowid`
- **ON CONFLICT clause**: leave it out of the table, and write ON CONFLICT in the INSERT.
  `create table notes (id int primary key on conflict replace) strict, without rowid` → `create table notes (id int primary key) strict, without rowid`
- **second …**: depends on the statement; here, write one after the columns, with every column of the key, as in PRIMARY KEY (a, b).
  `create table notes (id int primary key, b int primary key) strict, without rowid`
- **REFERENCES**: write REFERENCES p (id), and after it nothing, ON DELETE CASCADE, ON DELETE SET NULL, or ON DELETE NO ACTION.
- **foreign key action**: write nothing, ON DELETE CASCADE, ON DELETE SET NULL, or ON DELETE NO ACTION after the REFERENCES.
- **DEFERRABLE**, **ALTER TABLE DROP CONSTRAINT, since no table has a constraint with a name**: leave it out.
- **ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column**, **column named twice in a FOREIGN KEY**, **FOREIGN KEY to the column …, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL**, **parentheses around …**, **the column …, whose default is a CAST, on the table …, which has rows**, **the column …, which only a table without rows takes, on the table …, whose rows the transaction deleted**: the message says what to write.
- **CREATE TABLE**: write CREATE TABLE name (columns) STRICT, WITHOUT ROWID.
- **module argument**: no table does what it does; search with LIKE, or outside the database.
- **CREATE INDEX**: write CREATE INDEX name ON table (columns).
- **aggregate in a DEFAULT**, **subquery in a DEFAULT**, **join in DEFAULT**: read the value first, and give it in the INSERT, in one transaction.
- **function that a DEFAULT does not take**, **DEFAULT of more than 10,000 literals, operators, and calls**: give the value in each INSERT.
- **DEFAULT**: write DEFAULT and a literal, or an expression in parentheses.
- **ALTER TABLE**: write ALTER TABLE table ADD COLUMN column type; for any other change, create a table as it is to be, read the rows of the old one, insert them, and drop it, in one transaction.
- **ALTER COLUMN**, **RENAME COLUMN**, **RENAME TO**: create a table as it is to be, read the rows of the old one, insert them, and drop it, in one transaction.
- **ADD CHECK**: leave it out, and check the value in the application before the write.
- **ADD COLUMN**: write ALTER TABLE table ADD COLUMN column type.
- **PRIMARY KEY**: write PRIMARY KEY after the type of its column, or PRIMARY KEY (columns) after the columns.
- **UNIQUE**: write UNIQUE after the type of its column, or UNIQUE (columns) after the columns.
- **column name**: write the bare name of a column.
- **DROP**: write DROP TABLE name or DROP INDEX name.
- **index …**: leave out the last columns.

<!-- end -->

## INSERT, UPDATE, and DELETE

`INSERT` takes one or more rows of `VALUES`, whose values can be expressions. `ON CONFLICT DO NOTHING` skips a row that meets any other on a key. `ON CONFLICT (...) DO UPDATE` names the columns of the primary key or of one `UNIQUE`; `excluded.c` is the new value of `c`, and its `WHERE` takes conditions joined by `AND`, without `OR` and subqueries. To replace a row whole, as `INSERT OR REPLACE` does, set every column but the key.

`UPDATE` and `DELETE` write one table, without an alias, a join, or `WITH`. Their `WHERE` takes the conditions and subqueries of a `SELECT`; `SET` takes a scalar subquery as the whole value of a column, `VALUES` takes none, and both take a condition only inside `CASE` or `iif`. All three take `RETURNING`, with columns, `*`, and expressions.

```sql
insert into tags (id, post_id, tag) values (1, 2, 'db') on conflict (id) do update set post_id = excluded.post_id, tag = excluded.tag;
insert into tags (id, post_id, tag) values (1, 2, 'x'), (4, 2, 'y') on conflict do nothing returning id;
insert into tags values (1, 2, 'sql') on conflict (id) do update set tag = tag || ',' || excluded.tag where tag <> excluded.tag;
-- with ' Eve '
insert into users (id, name, active, created) values (lower(hex(randomblob(16))), trim(?), 1, current_timestamp);
-- with 1
update posts set views = views + 1, rating = null where id = ? returning id, views, views > 10 as popular;
update posts set title = upper(title) where user_id in (select id from users where active = 1);
delete from posts where rating is null and views < (select max(views) from posts) returning *;
```

### Write instead

<!-- refused: INSERT, UPDATE, and DELETE -->

- **INSERT OR IGNORE**: depends on the statement; here, write ON CONFLICT DO NOTHING, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column.
  `insert or ignore into tags (id, post_id, tag) values (1, 9, 'x')` → `insert into tags (id, post_id, tag) values (1, 9, 'x') on conflict do nothing`, where a row that breaks NOT NULL is an error instead of being left out
- **INSERT OR REPLACE**: depends on the statement; here, write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL.
  `insert or replace into tags (id, post_id, tag) values (1, 9, 'x')` → `insert into tags (id, post_id, tag) values (1, 9, 'x') on conflict (id) do update set post_id = excluded.post_id, tag = excluded.tag`
- **REPLACE**: depends on the statement; here, write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL.
  `replace into tags (id, post_id, tag) values (1, 9, 'x')` → `insert into tags (id, post_id, tag) values (1, 9, 'x') on conflict (id) do update set post_id = excluded.post_id, tag = excluded.tag`
- **INSERT OR …**: depends on the statement; here, leave OR ABORT out, which is what INSERT does.
  `insert or abort into tags (id, post_id, tag) values (9, 9, 'x')` → `insert into tags (id, post_id, tag) values (9, 9, 'x')`
- **INSERT with SELECT**: depends on the statement; here, read the rows with SELECT and insert them with one INSERT of several rows.
  `insert into tags (id, post_id, tag) select id + 100, id, title from posts where views > 5` → `select id + 100 as n, id, title from posts where views > 5` and `insert into tags (id, post_id, tag) values (101, 1, 'One'), (103, 3, 'Three')`
- **DEFAULT VALUES**: depends on the statement; here, name one column and give its default in VALUES, and leave the others out.
  `insert into tags default values`
- **UPDATE OR**: leave out OR ABORT, which an UPDATE does anyway; no rewrite as one statement is known to give these rows; read the rows with a SELECT and update each by its primary key, in one transaction: for OR IGNORE, leave out the ones that would break a key or a NOT NULL; for OR REPLACE, write none of the rows where one gives NULL to a column that takes none and has no default other than NULL, and otherwise delete the rows in their way first, and write the default for such a NULL; for OR FAIL, stop at the first that fails; and for OR ROLLBACK, roll back then.
  `update or ignore tags set post_id = 5 where id = 1` → `select id from tags where id = 1` and `update tags set post_id = 5 where id = 1`
- **FROM clause**: no rewrite as one statement is known to give these rows; read the keys and the values with a SELECT that joins the tables, and update each row by its primary key, in one transaction, or test the key with IN of a subquery.
  `update posts set views = 0 from users where users.id = posts.user_id and users.active = 1` → `update posts set views = 0 where user_id in (select id from users where active = 1)`
- **WITH clause**: depends on the statement; here, run its SELECT as a statement of its own and give what it reads as arguments.
  `with x as (select id from users where active = 0) delete from posts where user_id in (select id from x)` → `delete from posts where user_id in (select id from users where active = 0)`
- **SET of a list of columns**: write a = 1, b = 2 for (a, b) = (1, 2).
  `update posts set (views, title) = (1, 'x') where id = 1` → `update posts set views = 1, title = 'x' where id = 1`
- **column named twice**: name each column once; SQLite takes the first value in an INSERT and the last one in SET.
  `update tags set tag = 'x', tag = 'y' where id = 1` → `update tags set tag = 'y' where id = 1`
- **conflict target other than a column**: name the columns of the primary key or of a unique key alone, in parentheses.
  `insert into tags values (1, 1, 'x') on conflict (id + 0) do nothing`
- **WHERE of a conflict target**: leave it out; s4ql has no partial index that it could choose.
  `insert into tags values (1, 1, 'x') on conflict (id) where id > 0 do nothing` → `insert into tags values (1, 1, 'x') on conflict (id) do nothing`
- **assignment to a column of the conflict target**: leave it out where it is excluded.c of the column c itself, which it has already; delete the row and insert another one, in one transaction, to change a key.
  `insert into tags values (1, 5, 'x') on conflict (id) do update set id = excluded.id, tag = excluded.tag` → `insert into tags values (1, 5, 'x') on conflict (id) do update set tag = excluded.tag`
- **second ON CONFLICT clause**: depends on the statement; here, write one ON CONFLICT DO NOTHING if every clause does nothing and together they name the key and every other unique set of the table, and otherwise, for one row at a time and in one transaction, look for the row with the values of each clause, in their order, where one without a target stands for the key and every other unique set, the last declared first, but a key of one INTEGER column before the others of its table, and at the first that there is, run its change as an UPDATE, or nothing for DO NOTHING, and if there is none, the INSERT without a clause.
  `insert into tags values (1, 1, 'x') on conflict (id) do nothing on conflict (id) do nothing` → `insert into tags values (1, 1, 'x') on conflict (id) do nothing`
- **DO UPDATE without a conflict target**: depends on the statement; here, name the columns of one key or constraint of uniqueness, as in ON CONFLICT (email) DO UPDATE.
  `insert into tags values (1, 1, 'x') on conflict do update set tag = 'x'` → `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x'`
- **OR in DO UPDATE**: depends on the statement; here, for each row, write an INSERT of its own with DO NOTHING and, if it inserts no row, an UPDATE of the row of that key with the condition and with the values for excluded, all in one transaction.
  `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x' where tag = 'a' or post_id = 1`
- **alias without AS in RETURNING**: depends on the statement; here, write AS before it.
  `update posts set views = 1 where id = 1 returning id n` → `update posts set views = 1 where id = 1 returning id as n`
- **alias**: leave the alias out, and name the columns alone.
  `delete from posts as p where p.id = 1` → `delete from posts where id = 1`
- **column list**: write the names of the columns in parentheses, with commas between them.
- **RETURNING clause**: write RETURNING with columns, \*, and expressions of the table.
- **row of VALUES**: write the values of each row in parentheses, with commas between the rows.
- **assignment**: write column = value for each column.
- **REPLACE with ON CONFLICT**, **\* of a table in RETURNING**: the message says what to write.
- **SET beyond SQLite's limit**: make it smaller, or run it as several statements in one transaction.
- **INSERT**: write INSERT INTO table (columns) VALUES (...).
- **UPDATE**: write UPDATE table SET c = v WHERE ....
- **DELETE**: write DELETE FROM table WHERE ....

<!-- end -->

## The select list

A result column is a column, `*`, `t.*`, or an expression. A single condition is a value too: a comparison, `IS NULL`, `IN` of a list, `LIKE`, or `EXISTS` gives 1, 0, or `NULL`. For `AND` and `OR`, write `CASE WHEN`. A scalar subquery can be a whole result column, not a part of an expression; see [Subqueries](#subqueries).

An alias needs `AS`. `GROUP BY` and `ORDER BY` can name it, alone and not inside an expression; `WHERE` and `HAVING` cannot. `DISTINCT` stands without aggregates and `GROUP BY`. A `SELECT` without `FROM` gives one row.

```sql
select * from users;
select u.*, u.name || ' <' || coalesce(u.email, '') || '>' as label from users as u;
select id, age > 30 as older, email is null as hidden, name like 'a%' as a, id in ('u1', 'u2') as listed, exists (select id from tags) as tagged from users;
select id, case when active = 1 and age > 30 then 1 else 0 end as senior from users;
select distinct user_id from posts;
-- with 2
select 1 as one, ? + 1 as three;
```

### Write instead

<!-- refused: The select list -->

- **alias without AS**: write AS before the alias.
  `select name n from users` → `select name as n from users`
- **alias in WHERE**: write the value of the alias in its place.
  `select id, lower(name) as n from users where n = 'ann'` → `select id, lower(name) as n from users where lower(name) = 'ann'`
- **alias in HAVING**: write the value of the alias in its place.
  `select age + 1 as a, count(*) from users group by age having max(a) > 10` → `select age + 1 as a, count(*) from users group by age having max(age + 1) > 10`
- **alias in an expression of …**: the message says what to write.
  `select age + 1 as a, count(*) from users group by age order by max(a), age` → `select age + 1 as a, count(*) from users group by age order by max(age + 1), age`
- **alias in ON**, **alias in GROUP BY**: write the value of the alias in its place.
- **alias in ORDER BY**: write the value of the alias as a column of the list with another alias, and order by that.
- **SELECT DISTINCT of …**, **DISTINCT with …**: the message says what to write.
- **DISTINCT or ALL**: leave it out.
- **SELECT**: write SELECT with a list of columns or \*.
- **column**: write the bare name of a column.
- **result column**: write a column, an expression, or \*.

<!-- end -->

## FROM and joins

`FROM` holds one table, a join of up to eight, or one subquery or common table expression alone. The joins are `JOIN`, `INNER JOIN`, `CROSS JOIN`, and `LEFT JOIN`, in any mix, each with `ON`. A write itself takes no join, and neither does the subquery of `=` or `EXISTS`.

s4ql reads the tables in the order of the text and looks up the rows of each later one. So `ON` must compare, by `=`, the first column of the later table's primary key or of one of its indexes with a column of an earlier table, a literal, or a `?`. For an inner join, `WHERE` can do it too. Any further condition may follow. Where no key or index begins with the joined column, create an index on it.

```sql
select p.id, u.name from posts as p join users as u on u.id = p.user_id where u.active = 1;
select u.name, p.title from users as u left join posts as p on p.user_id = u.id and p.views > 5;
select u.id from users as u left join posts as p on p.user_id = u.id where p.id is null;
select p.id, parent.title as parent_title from posts as p left join posts as parent on parent.id = p.parent;
create index tags_post on tags (post_id);
select u.name, p.title, t.tag from users as u join posts as p on p.user_id = u.id join tags as t on t.post_id = p.id;
select id, title from (select id, title from posts where views > 5) as popular;
```

### Write instead

<!-- refused: FROM and joins -->

- **comma join**: write JOIN with the condition that ties the tables in ON, which compares a column of the later table by = with one of an earlier table.
  `select p.id, u.name from posts as p, users as u where u.id = p.user_id` → `select p.id, u.name from posts as p join users as u on u.id = p.user_id`
- **USING clause**: write ON a.c = b.c for USING (c), name the first table before c where it stands alone, and write the columns in place of \*.
  `select posts.id, tag from posts join tags using (id)` → `select posts.id, tag from posts join tags on posts.id = tags.id`
- **NATURAL join**: write JOIN with ON a.c = b.c for each column c that both tables have, name a table before those columns, and write the columns in place of \*.
  `select id, title, tag from posts natural join tags` → `select posts.id, title, tag from posts join tags on posts.id = tags.id`
- **RIGHT join**: depends on the statement; here, swap the tables and write LEFT JOIN.
  `select u.id, p.title from posts as p right join users as u on p.user_id = u.id` → `select u.id, p.title from users as u left join posts as p on p.user_id = u.id`
- **FULL join**: no rewrite as one statement is known to give these rows; run a LEFT JOIN, and then one with the tables the other way round WHERE the primary key of the first table IS NULL, in one transaction, and take the rows of both.
  `select u.id as u, p.id as p from posts as p full join users as u on p.user_id = u.id` → `select u.id as u, p.id as p from posts as p left join users as u on p.user_id = u.id` and `select u.id as u, p.id as p from users as u left join posts as p on p.user_id = u.id where p.id is null`
- **join without ON**: write ON with a condition that compares a column of the later table by = with one of an earlier table; for every pair of rows, read each table in a statement of its own, and pair them in the application.
  `select p.id, u.name from posts as p cross join users as u where u.id = p.user_id` → `select p.id, u.name from posts as p cross join users as u on u.id = p.user_id`
- **join without a lookup on …**: the message says what to write.
  `select p.id, q.id as q from posts as p join posts as q on q.views = p.views` → `create index posts_views on posts (views)` and `select p.id, q.id as q from posts as p join posts as q on q.views = p.views`
- **join in parentheses**: write the joins without the parentheses, in the order of the text.
  `select p.id from (posts as p join users as u on u.id = p.user_id)` → `select p.id from posts as p join users as u on u.id = p.user_id`
- **join operator**: write JOIN, INNER JOIN, CROSS JOIN, or LEFT JOIN.
  `select p.id from posts as p outer join users as u on u.id = p.user_id`
- **combination of join operators**: write JOIN, INNER JOIN, CROSS JOIN, or LEFT JOIN.
  `select p.id from posts as p inner left join users as u on u.id = p.user_id`
- **ON clause**: write its condition in WHERE.
  `select id from users on id = 'u1'` → `select id from users where id = 'u1'`
- **INDEXED BY**: leave it out; s4ql chooses the index.
  `select id from posts indexed by posts_user where user_id = 'u1'` → `select id from posts where user_id = 'u1'`
- **NOT INDEXED**: leave it out; s4ql chooses the index.
  `select id from posts not indexed where user_id = 'u1'` → `select id from posts where user_id = 'u1'`
- **table-valued function**: no rewrite as one statement is known to give these rows; compute the values in the application, and pass each as a parameter of its own, as in IN (?, ?).
  `select value from generate_series(1, 2)`
- **json\_each or json\_tree, for which SQL has nothing else**: depends on the statement; here, write x IN (?, ?) for a list of values that the application has, or select the document and walk it in the application.
  `select value from json_each('[1,2]')`
- **schema name**: leave it out; every table is in one schema.
  `select id from main.users` → `select id from users`
- **CTE or subquery in FROM beside another table**: the message says what to write.
  `select p.id, u.name from posts as p join (select id, name from users) as u on u.id = p.user_id`
- **RIGHT join after another join**, **left join without a lookup on …**, **ON that names …, a table after its join**, **ON of a left join that names …, a table after its join**, **LEFT JOIN of a join in parentheses**, **join of more than 8 tables**: the message says what to write.
- **join**: read the rows of the join in a SELECT of its own, and pass their keys to the statement.
- **table**: name a table.
- **subquery in FROM**: run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.

<!-- end -->

## Conditions

`WHERE`, `ON`, and `HAVING` take `=`, `<>`, `<`, `<=`, `>`, `>=`, `IS NULL`, `IS NOT NULL`, `IN`, `NOT IN`, `LIKE`, and `NOT LIKE`, joined by `AND`, `OR`, and parentheses. `WHERE` and `ON` also take `EXISTS` and `NOT EXISTS`. Either side of a comparison can be a column, a literal, a `?`, or an expression, and both sides must have one type. A value alone is no condition: write `active = 1` for `active`. Write the opposite operator for any other `NOT`.

`=` tells upper case from lower; compare `lower(v)` on both sides to ignore it. `LIKE` ignores the case of ASCII letters.

A `WHERE` finds rows by the primary key or an index through `=`, `IS NULL`, and a range on its first columns, joined by `AND`. `OR`, `IN`, `LIKE`, and an expression over a column only filter the rows that the other conditions find, or else the whole table.

```sql
select id from users where active = 1 and (age > 30 or age is null) and email is not null;
select id from posts where views >= 5 and views <= 20;
select id from posts where user_id in ('u1', 'u2') and id not in (3, 4);
select id from users where lower(name) = lower('BOB');
-- with '%50\%%'
select id from posts where title like ? escape '\';
-- with 1, 1
select id from posts where parent = ? or parent is null and ? is null;
```

### Write instead

<!-- refused: Conditions -->

- **COLLATE**: write lower(v) for v COLLATE NOCASE and rtrim(v) for v COLLATE RTRIM, on both sides of a comparison, leave COLLATE BINARY out, and in a table leave COLLATE out and write lower(c) in the queries.
  `select id from users where name = 'ann' collate nocase` → `select id from users where lower(name) = lower('ann')`
- **TRUE or FALSE**: write 1 for TRUE and 0 for FALSE, and 1 = 1 or 1 = 0 where it is the whole condition.
  `select id from users where active = true` → `select id from users where active = 1`, if no table of it has a column named true or false
- **BETWEEN**: write v >= low AND v \<= high, and v \< low OR v > high for NOT BETWEEN.
  `select id from posts where views between 5 and 20` → `select id from posts where views >= 5 and views <= 20`
- **… in a condition of CASE or iif**: depends on the statement; here, write >= and \<= with AND.
  `select case when views between 5 and 20 then 'x' else 'y' end as v from posts` → `select case when views >= 5 and views <= 20 then 'x' else 'y' end as v from posts`
- **condition of CASE or iif without a comparison**: depends on the statement; here, write \<> 0 after an integer, or \<> 0.0 after a real.
  `select iif(active, 'x', 'y') as v from users` → `select iif(active <> 0, 'x', 'y') as v from users`
- **TRUE or FALSE as a condition of CASE or iif**: depends on the statement; here, write 1 = 1 or 1 = 0, or "true" \<> 0 for a column of that name.
  `select iif(true, 'x', 'y') as v from users` → `select iif(1 = 1, 'x', 'y') as v from users`, if no table of it has a column named true or false
- **NOT operator before ->, whose text SQLite reads as a number, 0 also for 'true'**: depends on the statement; here, write CAST(x ->> '$.a' AS INTEGER) = 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) = 0.0 for another number, or x ->> '$.a' IS NULL for whether there is no value.
  `select id from events where not doc -> '$.ok'`
- **NOT operator**: write the opposite of the condition: \<> for =, >= for \<, NOT IN for IN, and for an AND the opposite of each side with OR.
  `select id from posts where not (views = 10 or rating is null)` → `select id from posts where (views <> 10 and rating is not null)`
- **IS with a value other than NULL**: write = and OR ... IS NULL, as in a = ? OR a IS NULL AND ? IS NULL for a IS ?, and a \<> 1 OR a IS NULL for a IS NOT 1.
  `select id from users where age is not 30` → `select id from users where age <> 30 or age is null`
- **IS DISTINCT FROM**: write = and OR ... IS NULL, as in a = ? OR a IS NULL AND ? IS NULL for a IS NOT DISTINCT FROM ?, and a \<> 1 OR a IS NULL for a IS DISTINCT FROM 1.
  `select id from users where age is not distinct from 30` → `select id from users where age = 30`
- **NULL test**: write IS NULL for ISNULL, and IS NOT NULL for NOTNULL and NOT NULL.
  `select id from users where email notnull` → `select id from users where email is not null`
- **value before IS**: write 1 = 0 for a literal that IS NULL and 1 = 1 for one that IS NOT NULL, or the other way round for NULL itself.
  `select id from users where null is null` → `select id from users where 1 = 1`
- **column reference**: compare the column with 0, as in active \<> 0.
  `select id from users where active` → `select id from users where active <> 0`
- **literal**: write 1 = 1 for a condition that is always true, and 1 = 0 for one that never is.
  `select id from users where 1` → `select id from users where 1 <> 0`
- **parameter**: compare it with 0, as in ? \<> 0.
  `select id from users where ?` → `select id from users where ? <> 0`, where an argument that stands alone as a condition is an integer, a real, or NULL
- **function call**: compare its value, as in f(v) \<> 0, or typeof(f(v)) = 'null' for f(v) IS NULL.
  `select id from users where lower(name) is null` → `select id from users where typeof(lower(name)) = 'null'`
- **unary operator**: compare its value, as in -v \<> 0.
  `select id from posts where -views` → `select id from posts where -views <> 0`
- **AND as a value**: write CASE WHEN a AND b THEN 1 WHEN it is false THEN 0 END, with a WHEN for each side of an OR.
  `select id, active = 1 and age > 30 as v from users` → `select id, case when active = 1 and age > 30 then 1 when active <> 1 then 0 when age <= 30 then 0 end as v from users`
- **OR as …**: depends on the statement; here, select each condition as a result column of its own.
  `select id, active = 1 or age > 30 as v from users` → `select id, case when active = 1 then 1 when age > 30 then 1 when active <> 1 and age <= 30 then 0 end as v from users`
- **OR in SET**: write CASE WHEN a THEN 1 WHEN b THEN 1 WHEN both are false THEN 0 END.
  `update users set active = (age = 30 or age is null)` → `update users set active = case when age = 30 then 1 when age is null then 1 when age <> 30 and age is not null then 0 end`
- **comparison as an operand**: write CASE WHEN a = b THEN 1 WHEN a \<> b THEN 0 END in its place.
  `select sum(active = 1) as n from users` → `select sum(case when active = 1 then 1 when active <> 1 then 0 end) as n from users`
- **IN as an operand**: write CASE WHEN a IN (...) THEN 1 WHEN a NOT IN (...) THEN 0 END in its place.
  `select id from users where (id in ('u1', 'u2')) = 1` → `select id from users where case when id in ('u1', 'u2') then 1 when id not in ('u1', 'u2') then 0 end = 1`
- **EXISTS as an operand**: leave the comparison out, as in EXISTS (...) for EXISTS (...) = 1, or run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.
  `select id, exists (select id from posts) + 1 as n from users` → `select exists (select id from posts) as v` and `select id, 2 as n from users`
- **EXISTS in a sort key**: depends on the statement; here, give it an alias as a result column of a subquery in FROM, and name the alias in its place.
  `select count(*) as n from users group by exists (select id from posts where user_id = users.id)` → `select count(*) as n from (select exists (select id from posts where user_id = users.id) as e from users) as x group by e`
- **EXISTS in …**: in SET, select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction.
  `update users set active = exists (select id from posts where views > 5) where id = 'u1'` → `select exists (select id from posts where views > 5) as v` and `update users set active = 1 where id = 'u1'`
- **LIKE in …**: write CASE WHEN a LIKE b THEN 1 WHEN a NOT LIKE b THEN 0 END in its place.
  `update users set active = name like 'a%'`
- **GLOB**: depends on the statement; here, write LIKE with % for \*, and \_ for ? and for a class such as \[a-z], which takes the two cases of an ASCII letter as one, and test the rest in the application, or, for a prefix, write its range, as in v >= 'ab' AND v \< 'ac'.
  `select id from users where name glob 'A*'` → `select id from users where name >= 'A' and name < 'B'`
- **function like**: depends on the statement; here, write the operator, as in v LIKE p for like(p, v).
  `select id from users where like('a%', name)` → `select id from users where name like 'a%'`
- **row value**: depends on the statement; here, compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a \<> 1 OR b \<> 2) AND (a \<> 3 OR b \<> 4)) for NOT IN.
  `select id from posts where (views, id) > (3, 2)` → `select id from posts where views > 3 or views = 3 and id > 2`
- **empty IN list**: depends on the statement; here, write 0 for IN and 1 for NOT IN, or as a condition 1 = 0 and 1 = 1.
  `select id from users where id in ()` → `select id from users where 1 = 0`
- **WHERE without FROM**: write FROM (SELECT 1 AS x) AS one before it, which has one row.
  `select 1 as v where 1 = 1` → `select 1 as v from (select 1 as x) as one where 1 = 1`
- **IN**: write CASE WHEN a IN (...) THEN 1 WHEN a NOT IN (...) THEN 0 END in its place.
  `update users set active = name in ('Ann', 'bob')` → `update users set active = case when name in ('Ann', 'bob') then 1 when name not in ('Ann', 'bob') then 0 end`
- **IS**: write CASE WHEN a IS NULL THEN 1 ELSE 0 END in its place.
  `update users set active = email is null where id = 'u1'` → `update users set active = case when email is null then 1 else 0 end where id = 'u1'`
- **CASE**: compare its value, as in CASE ... END \<> 0, or typeof(CASE ... END) = 'null' for a test for NULL.
- **CAST**: compare its value, as in CAST(v AS INTEGER) \<> 0, or typeof(CAST(v AS INTEGER)) = 'null' for a test for NULL.
- **OR in …**: write CASE WHEN a THEN 1 WHEN b THEN 1 WHEN both are false THEN 0 END.
- **condition as a value of CASE or a function**: write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in its place.
- **value of a condition in parentheses**, **LIKE as an operand**, **LIKE tested for NULL**, **COLLATE beside LIKE**, **NOT GLOB**, **REGEXP, …**, **NOT REGEXP, …**, **MATCH, …**, **NOT MATCH, …**, **row value before IN**: the message says what to write.
- **EXISTS**: run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.
- **LIKE**: write CASE WHEN a LIKE b THEN 1 WHEN a NOT LIKE b THEN 0 END in its place.
- **WHERE clause**: test the rows in the application.
- **WHEN**: write WHEN with a condition and THEN with a value.

<!-- end -->

## Subqueries

A subquery stands in a condition, in one of three forms, or is a whole result column. None can hold another subquery.

- **`v = (SELECT ...)`**, with any comparison, in `WHERE` and `ON`: one column or one aggregate, from one table. More than one row is an error, so select by a key, or add `ORDER BY` and `LIMIT 1`. Such a subquery can also be a whole result column, or the whole value of a column in `SET`.
- **`v IN (SELECT ...)`** and `NOT IN`, in `WHERE`, `ON`, and `HAVING`: one column of any `SELECT`, also with joins and `GROUP BY`. Where the column can be `NULL`, add `IS NOT NULL` to the subquery of a `NOT IN`, which otherwise holds for no row.
- **`EXISTS (SELECT ...)`** and `NOT EXISTS`, in `WHERE` and `ON`: any columns, from one table. `EXISTS` can also be a whole result column.

A subquery can name columns of the statement around it, except in `HAVING`, and beside an aggregate, `GROUP BY`, or `DISTINCT` in the select list. It then runs once for each row, so give its table a key or an index on the column that it compares.

```sql
select id, title from posts where user_id = (select id from users where email = 'ann@x');
select id from posts where views = (select max(views) from posts);
select id from tags where post_id = (select id from posts order by views desc, id limit 1) order by id;
select id from users where id in (select user_id from posts where views > 5);
select id from posts where id not in (select parent from posts where parent is not null);
select id from users where id in (select p.user_id from tags as t join posts as p on p.id = t.post_id group by p.user_id having count(*) > 1);
select id from users where exists (select id from tags where tag = 'go');
select id from users where not exists (select id from posts where posts.user_id = users.id);
select id, name, (select count(*) from posts where posts.user_id = users.id) as posts from users;
update users set age = (select count(*) from posts where posts.user_id = users.id) where id = 'u1';
```

### Write instead

<!-- refused: Subqueries -->

- **alias in a subquery**: leave the alias out, and where the subquery reads it, write its expression in its place.
  `select id from users where exists (select id as n from posts)` → `select id from users where exists (select id from posts)`
- **\* and another result column**: select the one column that is compared; SQLite gives an error too.
  `select id from posts where user_id = (select *, id from users)`
- **\* of a table**: write \* alone.
  `select id from users where exists (select posts.* from posts where views > 5)` → `select id from users where exists (select * from posts where views > 5)`
- **SELECT without FROM**: leave the condition out if it is EXISTS, which such a subquery always meets, or write the value in place of the subquery.
  `select id from users where exists (select 1)` → `select id from users`
- **result column other than a column or \***: run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.
  `select id from posts where views = (select age - 26 from users where id = 'u1')` → `select age - 26 as v from users where id = 'u1'` and `select id from posts where views = 4`
- **IN …**: run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.
  `select id from users where id in (select 'u1')`
- **subquery in an IN list**: depends on the statement; here, in a condition, write a = (SELECT ...) OR a IN (...), or, for NOT IN, a \<> (SELECT ...) AND a NOT IN (...).
  `select id from users where id in ((select user_id from posts where id = 1), 'u2')` → `select id from users where id = (select user_id from posts where id = 1) or id in ('u2')`
- **column with the name of a table**: leave the name of the schema out, and in an index or a key that of the table too.
  `select main.posts.id from posts` → `select posts.id from posts`
- **correlated subquery in …**: the message says what to write.
  `select distinct name, (select count(*) from posts where user_id = users.id) as n from users` → `select distinct * from (select name, (select count(*) from posts where user_id = users.id) as n from users) as x`
- **aggregate of columns outside a subquery alone, …**: the message says what to write.
  `select (select max(users.id) from posts) as v from users` → `select max(id) as v from users` and `select exists (select id from posts) as posted`
- **subquery in …**: depends on the statement; here, run the inner SELECT as a statement of its own first, and write what it gives as arguments, or, where it names a column outside it, read the rows of the statement first, without the subquery and any LIMIT, DISTINCT, GROUP BY, or aggregate, and run the SELECT around it for each of them in the same transaction, after any WITH of the statement, and with the columns of the row as arguments.
  `select id from users where id = (select user_id from posts where id = (select post_id from tags where id = 3))` → `select post_id from tags where id = 3` and `select id from users where id = (select user_id from posts where id = 3)`
- **subquery of more than one column**: select the one column that is compared; SQLite gives an error too.
  `select id from posts where user_id = (select id, name from users where id = 'u1')`
- **subquery of \* …**: select the one column that is compared; SQLite gives an error too.
  `select id from users where (select * from posts) = 1`
- **aggregate in a subquery**: leave EXISTS out, since an aggregate without GROUP BY always gives a row, or write (SELECT count(\*) FROM ...) > 0 to ask whether there are rows.
  `select id from users where exists (select count(*) from posts)` → `select id from users`
- **GROUP BY clause**: in place of a \*, select the columns of GROUP BY and aggregates, the values that a group has; leave GROUP BY out of an EXISTS without HAVING; for another subquery, run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.
  `select id from users where exists (select user_id from posts group by user_id)` → `select id from users where exists (select user_id from posts)`
- **join in …**, **subquery**, **subquery after a sign**: run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.
- **subquery in FROM of a subquery**, **subquery beside LIKE**, **DISTINCT of a column outside a subquery**, **date or time in the select list of a subquery**: the message says what to write.
- **second subquery of \* of more than one column**: select the one column that is compared; SQLite gives an error too.
- **competing …**: correct the statement; SQLite gives an error for it too, or a value that no application wants.

<!-- end -->

## Aggregates and GROUP BY

The aggregates are `count(*)`, `count(v)`, `count(DISTINCT v)`, `min`, `max`, `sum`, and `avg`, of columns and expressions, also inside expressions. As in SQLite, `sum` of no rows is `NULL`; write `coalesce(sum(v), 0)`.

`GROUP BY` takes columns, expressions, aliases, and positions. Every column in the select list, `HAVING`, and `ORDER BY` must stand in `GROUP BY` or in an aggregate; SQLite's arbitrary row is refused. `HAVING` repeats the aggregate instead of naming its alias. For a count beside each row, use a `LEFT JOIN` and count a column of the later table, or a [subquery](#subqueries).

```sql
select count(*) as n, coalesce(sum(views), 0) as views, avg(rating) as rating, max(views) - min(views) as spread from posts;
select user_id, count(*) as n, count(distinct views) as different from posts group by user_id having count(*) > 1 order by n desc, user_id;
select substr(created, 1, 7) as month, count(case when active = 1 then 1 end) as active from users group by month order by month;
select u.id, u.name, count(p.id) as posts from users as u left join posts as p on p.user_id = u.id group by u.id, u.name;
```

### Write instead

<!-- refused: Aggregates and GROUP BY -->

- **column named twice in GROUP BY**: depends on the statement; here, leave out the later one.
  `select user_id, count(*) from posts group by user_id, user_id` → `select user_id, count(*) from posts group by user_id`
- **\* beside an aggregate**: no rewrite as one statement is known to give these rows; SQLite gives an arbitrary row of the table; read the rows and the aggregate in two statements of one transaction.
  `select *, count(*) from users` → `select * from users` and `select count(*) from users`
- **\* with GROUP BY**: name each column of the table in the list and in GROUP BY.
  `select *, count(*) from tags group by id` → `select id, post_id, tag, count(*) from tags group by id, post_id, tag`
- **HAVING other than a condition**: compare the value with 0, as in count(\*) \<> 0, or run an EXISTS in a statement of its own first, in the same transaction, and leave it out or run no statement by its value.
  `select user_id from posts group by user_id having count(*)` → `select user_id from posts group by user_id having count(*) <> 0`
- **HAVING clause**: write HAVING after GROUP BY, or test an aggregate of the whole table in the application.
  `select 1 having 1 = 1`
- **aggregate other than count, min, max, sum, or avg**: no rewrite as one statement is known to give these rows; read the rows, ordered by the columns of GROUP BY, and compute group\_concat, total, or another aggregate in the application.
  `select user_id, group_concat(title) from posts group by user_id` → `select user_id, title from posts order by user_id, id` and `select user_id, count(*) as n from posts group by user_id`
- **FILTER clause**: write count(CASE WHEN c THEN 1 END) for count(\*) FILTER (WHERE c), and sum(CASE WHEN c THEN v END) for sum(v) FILTER (WHERE c).
  `select count(*) filter (where active = 1) as n from users` → `select count(case when active = 1 then 1 end) as n from users`
- **column beside an aggregate**: group by the column, or read it in a statement of its own: SQLite gives it from an arbitrary row, or for one min or max from the row that has it, which ORDER BY with the primary key and LIMIT 1 gives, without a row where there is none to read.
  `select id, max(views) from posts` → `select id, views from posts where views is not null order by views desc, id limit 1`
- **column outside GROUP BY**: add the column to GROUP BY where the others decide it, read its min or max, or write the value of an alias in place of the alias in HAVING.
  `select user_id, count(*) as n from posts group by user_id having n > 1` → `select user_id, count(*) as n from posts group by user_id having count(*) > 1`
- **aggregate without FROM**: write its value, which is that of one row: 1 for count(\*), and v for max(v).
  `select count(*) as n` → `select 1 as n`
- **second aggregate …**: correct the statement; SQLite gives an error for it too, or a value that no application wants.
  `select min(age) from users where min(age) = 1 and min(age) = 2`
- **count without \***: write count(\*).
  `select count() as n from users` → `select count(*) as n from users`
- **value in GROUP BY**: depends on the statement; here, leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(\*) > 0 to HAVING.
  `select count(*) as n from users group by 'x'`
- **ORDER BY clause**: leave it out of a call; the order changes no count, min, or max, and no sum of integers that does not overflow on its way, and a sum or avg of reals is rounded in the order of the rows, so read the rows in the order that you want and add them in the application where that matters.
  `select max(views order by id) as n from posts` → `select max(views) as n from posts`
- **DISTINCT in …**, **ALL in a call**: the message says what to write.
- **duplicate aggregate with randomblob**: write the aggregate once, and read its value twice in the application.

<!-- end -->

## ORDER BY and LIMIT

`ORDER BY` takes columns, aliases, and positions, and with `GROUP BY` also the grouped expressions and aggregates, each `ASC` or `DESC`. Give any other expression an alias in the select list. `NULL` sorts first ascending and last descending. Without `ORDER BY`, the order of the rows changes from one query to the next.

`LIMIT` takes an integer or a `?`, and needs an `ORDER BY` in which no two rows can tie. It must name:

- every column of the primary key of each table in `FROM`, even where `WHERE` leaves one row or the `ORDER BY` has a `UNIQUE` column;
- with `GROUP BY`, every grouping term;
- with `DISTINCT`, every result column, or those primary keys if the list holds them;
- with `UNION` or `UNION ALL`, every result column.

An aggregate without `GROUP BY` gives one row and takes no `LIMIT`.

```sql
select id, name from users order by age desc, id;
select id, lower(name) as sort_name from users order by sort_name, id limit 10;
select id from users where email = 'ann@x' order by id limit 1;
select p.id, u.name from posts as p join users as u on u.id = p.user_id order by p.views desc, p.id, u.id limit 10;
select user_id, count(*) as n from posts group by user_id order by count(*) desc, user_id limit 3;
```

In place of `OFFSET`, page by key: pass the values of the last row of a page to the query of the next. Here a page ended with 10 views and the id 3.

```sql
select id, title, views from posts order by views desc, id limit 2;
-- with 10, 10, 3, 2
select id, title, views from posts where views <= ? and (views < ? or id > ?) order by views desc, id limit ?;
```

### Write instead

<!-- refused: ORDER BY and LIMIT -->

- **column named twice in ORDER BY**: depends on the statement; here, leave out the later one.
  `select id from users order by name, id, name` → `select id from users order by name, id`
- **ORDER BY other than a GROUP BY column**: order by a column of GROUP BY, an aggregate, or the alias of a value of the select list.
  `select user_id, count(*) as n from posts group by user_id order by n + 1, user_id` → `select user_id, count(*) as n from posts group by user_id order by n, user_id`
- **ORDER BY with an aggregate**: leave it out; an aggregate without GROUP BY gives one row, and none under LIMIT 0 or an OFFSET of 1 or more, for which no statement is needed.
  `select count(*) as n from users order by id` → `select count(*) as n from users`
- **ORDER BY an aggregate …**: add LIMIT 1 to the scalar subquery, and the column of GROUP BY to its ORDER BY; SQLite takes its first row.
  `select id from users where id = (select user_id from posts group by user_id order by count(*) desc)` → `select id from users where id = (select user_id from posts group by user_id order by count(*) desc, user_id limit 1)`
- **parentheses in …**: depends on the statement; here, leave them out.
  `select id from users order by (name), id` → `select id from users order by name, id`
- **expression in ORDER BY**: depends on the statement; here, add it to the select list with an alias that is no column, and order by the alias.
  `select id from users order by lower(name), id` → `select id from (select id, lower(name) as key1 from users) as sorted order by key1, id`
- **ORDER BY without FROM**: leave it out; there is one row.
  `select 1 as n order by n` → `select 1 as n`
- **ORDER BY …**: the message says what to write.
  `select distinct name from users order by created`
- **NULLS FIRST or NULLS LAST**: leave out ASC NULLS FIRST and DESC NULLS LAST, which SQLite's order has already, and order by whether the value is NULL first for the other two.
  `select id from users order by age asc nulls last, id` → `select id from (select id, age as key1, age is null as key2 from users) as sorted order by key2 asc, key1 asc, id`
- **OFFSET**: read the page after the last row that the application has, as in WHERE id > ? ORDER BY id LIMIT 10 with its key, or number the rows with row\_number() in a subquery in FROM.
  `select id from users order by id limit 2 offset 1` → `select id from (select id, row_number() over (order by id) as place from users) as page where place > 1 order by id limit 2`
- **LIMIT with an aggregate**: leave it out; an aggregate without GROUP BY gives one row, and none under LIMIT 0 or an OFFSET of 1 or more, for which no statement is needed.
  `select count(*) as n from users limit 1` → `select count(*) as n from users`
- **LIMIT without FROM**: leave it out; there is one row, and none under LIMIT 0 or an OFFSET of 1 or more, for which no statement is needed.
  `select 1 as n limit 1` → `select 1 as n`
- **LIMIT without ORDER BY on every GROUP BY column**: add the columns of GROUP BY to the ORDER BY, so that no two groups tie.
  `select user_id, count(*) as n from posts group by user_id order by n desc limit 1` → `select user_id, count(*) as n from posts group by user_id order by n desc, user_id limit 1`
- **LIMIT without ORDER BY**: the message says what to write.
  `select id from users limit 2` → `select id from users order by id limit 2`
- **LIMIT under an ORDER BY that can tie**: the message says what to write.
  `select id from posts order by views desc limit 2` → `select id from posts order by views desc, id limit 2`
- **LIMIT on …**: the message says what to write.
  `select p.id, u.name from posts as p join users as u on u.id = p.user_id order by p.id limit 2` → `select p.id, u.name from posts as p join users as u on u.id = p.user_id order by p.id, u.id limit 2`
- **LIMIT of an expression**: compute the number in the application, and write it or pass it as a ?.
  `select id from users order by id limit 1 + 1` → `select id from users order by id limit 2`
- **LIMIT other than an integer**: write an integer, without quotes.
  `select id from users order by id limit '2'` → `select id from users order by id limit 2`
- **negative LIMIT**: leave LIMIT out, which gives every row.
  `select id from users order by id limit -1` → `select id from users order by id`
- **position in …**, **value in ORDER BY**, **ORDER BY without LIMIT in …**, **LIMIT over …**: the message says what to write.
- **ordering term**: order by a column of the select list.
- **LIMIT clause**: leave it out, or read the keys of the rows with a SELECT with LIMIT first, and write them with IN, in one transaction.

<!-- end -->

## WITH and compound selects

`WITH` stands before a top-level `SELECT`. A common table expression, like a subquery in `FROM`, is read alone: by the `SELECT`, by an arm of a `UNION`, or by another common table expression, but not in a join or in the subquery of a condition. Its `SELECT` takes an `ORDER BY` only with a `LIMIT`. It cannot read itself.

`UNION ALL` and `UNION` join `SELECT`s with as many columns each. `ORDER BY` and `LIMIT` after the last one hold for all; an arm that needs its own goes in a subquery in `FROM`. `UNION` and `ORDER BY` need one type for each column in all arms.

```sql
with totals as (select user_id, sum(views) as views from posts group by user_id) select user_id, views from totals where views > 5 order by views desc, user_id limit 10;
with popular as (select id, user_id from posts where views > 5), authors (id) as (select distinct user_id from popular) select id from authors;
select 'post' as kind, id, title as name from posts union all select 'tag', id, tag from tags order by kind, id, name limit 5;
select user_id from posts union select id from users order by 1;
select id from (select id from posts order by views desc, id limit 1) as top union all select id from tags order by id;
```

### Write instead

<!-- refused: WITH and compound selects -->

- **WITH RECURSIVE**: depends on the statement; here, leave out RECURSIVE where no CTE reads itself, and read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next.
  `with recursive x as (select id from users) select id from x` → `with x as (select id from users) select id from x`
- **CTE that reads itself**: depends on the statement; here, read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next.
  `with c (id) as (select id from posts where id = 1 union all select p.id from posts as p join c on p.parent = c.id) select id from c`
- **part of a CTE that nothing reads**: depends on the statement; here, leave out the CTE.
  `with x as (select id from posts order by id) select id from users where id = 'u1'` → `select id from users where id = 'u1'`
- **MATERIALIZED**: depends on the statement; here, leave out the hint, which changes no row.
  `with x as materialized (select id from users) select id from x` → `with x as (select id from users) select id from x`
- **VALUES …**: depends on the statement; here, write SELECT with the values of one row, without FROM, once for each row, with UNION ALL between them.
  `values (1), (2)` → `select 1 as column1 union all select 2`
- **EXCEPT**: depends on the statement; here, write SELECT a FROM (SELECT a, 1 AS select\_no FROM ... UNION SELECT a, 2 FROM ...) GROUP BY a HAVING max(select\_no) = 1, with the name of each result column in place of a, or, for one column of one type without NULL, SELECT DISTINCT a FROM ... WHERE a NOT IN (SELECT a FROM ...); where several SELECTs stand before the EXCEPT, the first of the two is all of them, in a subquery in FROM.
  `select id from users except select user_id from posts` → `select distinct id from users where id not in (select user_id from posts)`
- **INTERSECT**: depends on the statement; here, write SELECT a FROM (SELECT a, 1 AS select\_no FROM ... UNION SELECT a, 2 FROM ...) GROUP BY a HAVING count(\*) = 2, with the name of each result column in place of a, or, for one column of one type without NULL, SELECT DISTINCT a FROM ... WHERE a IN (SELECT a FROM ...); where several SELECTs stand before the INTERSECT, the first of the two is all of them, in a subquery in FROM.
  `select id from users intersect select user_id from posts` → `select distinct id from users where id in (select user_id from posts)`
- **compound SELECT …**: depends on the statement; here, run it in a statement of its own first, and give its value as an argument, NULL without a row, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments.
  `select id from users where id = (select max(id) from users union all select 'x')`
- **CTE in a subquery**, **more than five columns of one name in a CTE or a subquery in FROM**: the message says what to write.
- **common table expression**: write WITH name AS (SELECT ...) before the SELECT that reads it.
- **VALUES**: write a SELECT for each row, joined by UNION ALL.
- **compound SELECT**: run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?.

<!-- end -->

## Window functions

There are two window functions, each a whole result column. `count(*) OVER ()` gives the number of rows before the `LIMIT`. `row_number() OVER (PARTITION BY ... ORDER BY ...)` numbers the rows from 1 in each partition; the terms of `PARTITION BY` and `ORDER BY` together must include the primary key of each table. Filter by the number in a `SELECT` around it, as for the best row of each group.

```sql
select id, title, count(*) over () as total from posts where user_id = 'u1' order by id limit 1;
select id, row_number() over (order by views desc, id) as place from posts order by place;
with ranked as (select id, user_id, title, row_number() over (partition by user_id order by views desc, id) as n from posts) select id, user_id, title from ranked where n = 1 order by id;
```

### Write instead

<!-- refused: Window functions -->

- **row\_number …**: the message says what to write.
  `select id, row_number() over (order by views) as n from posts` → `select id, row_number() over (order by views, id) as n from posts`
- **window function …**: depends on the statement; here, select the rows with the terms of the window in ORDER BY, and compute the value in the application.
  `select id, rank() over (order by views) as n from posts`
- **WINDOW clause**: write the window in the parentheses after OVER.
  `select id from posts window w as (order by id)` → `select id from posts`
- **named window**: depends on the statement; here, write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER.
  `select id, row_number() over w as n from posts window w as (order by id)` → `select id, row_number() over (order by id) as n from posts`
- **FILTER beside …**, **NULLS FIRST or NULLS LAST in a window**, **row\_number over …**, **count(\*) over () in ORDER BY**, **window frame of row\_number**, **\* in row\_number**, **OVER after …**, **aggregate in a window**, **aggregate over a window**, **aggregate over a window with GROUP BY**, **constant …**, **expression with …**: the message says what to write.
- **OVER clause**: s4ql has row\_number() OVER (... ORDER BY ...) and count(\*) OVER () in the select list; compute any other window function in the application.
- **window definition**, **window**: write the window in the parentheses after OVER.
- **window frame**: leave it out.
- **frame bound**: leave the frame out.

<!-- end -->

## Expressions and functions

Expressions run in the select list, in conditions, in `VALUES`, `SET`, and `RETURNING`, and, without columns, in a `DEFAULT`.

- **Operators:** `+`, `-`, `*`, `/`, a unary `-`, and `||`. Integers divide to an integer. An overflow and a division by zero are errors, which match `s4ql.ErrEvaluation`.
- **Choice:** `CASE`, `coalesce`, `ifnull`, `nullif`, and `iif`.
- **Text:** `lower`, `upper`, `length`, `octet_length`, `substr`, `replace`, `trim`, `ltrim`, `rtrim`, `instr`, `unicode`, `char`, and `hex`.
- **Numbers and types:** `abs`, `round`, `min` and `max` of several values, `typeof`, and `CAST` to `INTEGER`, `REAL`, `TEXT`, or `BLOB`.
- **The current time,** in UTC and the same throughout a statement: `CURRENT_TIMESTAMP`, `CURRENT_DATE`, `CURRENT_TIME`, `datetime()`, `date()`, `time()`, `unixepoch()`, `julianday()`, and `strftime(format, 'now')`. Compute any other time in the application.
- **Random bytes:** `randomblob(n)`.
- **JSON in a text:** `doc -> '$.path'` gives the JSON text of a value, `CAST(doc ->> '$.path' AS TEXT)`, `AS INTEGER`, or `AS REAL` the value itself, and `doc ->> '$.path' IS NULL` whether there is none. The path is a string in the statement and starts with `$`. A document that is not strict JSON is an error, and so is a value of another type than the `CAST`. A JSON `null` in a `CAST` is NULL. What to write instead of a form of JSON depends on what the field holds, so check it for the values that your documents have.

```sql
select views * 2 - 1 as a, views / 3 as whole, views / 3.0 as exact, -(views + 1) as b from posts;
select upper(substr(title, 1, 1)) || substr(title, 2) as title, replace(title, 'o', '0') as zeros, length(trim(title)) as size, instr(title, 'e') as place from posts;
select coalesce(rating, 0.0) as rating, nullif(views, 0) as views, iif(views > 5, 'hot', 'new') as state, case user_id when 'u1' then 'Ann' else 'other' end as author from posts;
select abs(-3) as a, round(2.567, 2) as b, min(3, 1) as c, max('a', 'b') as d, typeof(1.5) as e, hex(x'ff') as f;
select id from users where substr(created, 1, 7) = strftime('%Y-%m', 'now');
select cast(doc ->> '$.kind' as text) as kind, sum(cast(doc ->> '$.n' as integer)) as n from events where doc ->> '$.kind' is not null group by cast(doc ->> '$.kind' as text);
select id, doc -> '$.tags' as tags, cast(doc ->> '$.tags[0]' as text) as first from events where cast(doc ->> '$.ok' as integer) = 1;
```

### Write instead

<!-- refused: Expressions and functions -->

- **\* as an argument**: name a column; only count takes \*.
  `select hex(*) from users`
- **binary operator**: write CASE WHEN a = b THEN 1 WHEN a \<> b THEN 0 END for a comparison as a value, and a - a / b \* b for a % b of integers, and compute &, \|, \<\<, and >> in the application.
  `select id from posts where id % 2 = 0` → `select id from posts where id - id / 2 * 2 = 0`
- **~ operator**: write -v - 1 for ~v.
  `select ~views as v from posts` → `select -views - 1 as v from posts`
- **+ sign**: leave it out; the value is the same.
  `select id from posts where +views = 10` → `select id from posts where views = 10`
- **second sign**: leave both out, or keep the minus of - and +.
  `select id from posts where views = - -10` → `select id from posts where views = 10`
- **… after a sign**: write the number itself, as in -10, or CAST(v AS INTEGER) in parentheses; -NULL is NULL.
  `select id from posts where views = -'10'` → `select id from posts where views = -10`
- **parentheses**: leave them out; the value is the same.
  `select id from users where (id) = 'u1'` → `select id from users where id = 'u1'`
- **function that s4ql does not have**: depends on the statement; here, select the column and compute the value in the application.
  `select soundex(title) from posts`
- **random other than randomblob**: draw the number in the application, and pass it as a ?.
  `select id from users where random() > 0`
- **strftime without a format**: write a format and 'now', as in strftime('%Y-%m-%d', 'now').
  `select strftime()`
- **modifier of a date and time function**: depends on the statement; here, compute the value in the application and pass it as a ?.
  `select datetime('now', '-1 day')`
- **time value other than 'now'**: depends on the statement; here, compute the value in the application and pass it as a ?.
  `select date('2026-01-01')`
- **wrong number of arguments**: give the function the arguments that it takes; SQLite gives an error too.
  `select lower(name, 'x') from users`
- **type of CAST other than INTEGER, REAL, TEXT, and BLOB**: depends on the statement; here, write TEXT.
  `select cast(views as varchar) as v from posts` → `select cast(views as text) as v from posts`
- **length of randomblob below 1**: write a length from 1.
  `select hex(randomblob(0))`
- **->> without a CAST directly around it**: depends on the statement; here, write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field.
  `select doc ->> '$.kind' as kind from events` → `select cast(doc ->> '$.kind' as text) as kind from events`
- **type of CAST around ->> other than TEXT, INTEGER, and REAL**: depends on the statement; here, write TEXT for a string, INTEGER for a number without a fraction or a boolean, or REAL for any number.
  `select cast(doc ->> '$.n' as numeric) as n from events` → `select cast(doc ->> '$.n' as integer) as n from events`
- **CAST of ->> to BLOB**: depends on the statement; here, write CAST(CAST(x ->> '$.a' AS TEXT) AS BLOB) for a string.
  `select cast(doc ->> '$.kind' as blob) as v from events` → `select cast(cast(doc ->> '$.kind' as text) as blob) as v from events`
- **CAST of ->> tested for NULL**: depends on the statement; here, write x ->> '$.a' IS NULL, or IS NOT NULL.
  `select id from events where cast(doc ->> '$.kind' as text) is null` → `select id from events where doc ->> '$.kind' is null`
- **CAST of -> to TEXT**: depends on the statement; here, write CAST(x ->> '$.a' AS TEXT) for a string, or leave out the CAST for the text of JSON.
  `select cast(doc -> '$.tags' as text) as tags from events` → `select doc -> '$.tags' as tags from events`
- **CAST of -> to a number**: depends on the statement; here, write CAST(x ->> '$.a' AS INTEGER), or AS REAL.
  `select cast(doc -> '$.n' as integer) as n from events` → `select cast(doc ->> '$.n' as integer) as n from events`
- **-> as a number, which gives the text of JSON**: depends on the statement; here, write CAST(x ->> '$.a' AS INTEGER), or AS REAL.
  `select doc -> '$.n' + 1 as n from events` → `select cast(doc ->> '$.n' as integer) + 1 as n from events`
- **-> compared by its order, which is that of the text of JSON, where '10' is below '9'**: depends on the statement; here, write CAST(x ->> '$.a' AS INTEGER), AS REAL, or AS TEXT.
  `select id from events where doc -> '$.kind' > '"login"' and id < 3` → `select id from events where cast(doc ->> '$.kind' as text) > 'login' and id < 3`
- **-> compared with another value than a text of JSON in the statement**: depends on the statement; here, write CAST(x ->> '$.a' AS TEXT) = 'x', AS INTEGER, or AS REAL, or, for an object, an array, a boolean, or null, its text, as in x -> '$.a' = '\[]' or x -> '$.a' = 'true'.
  `select id from events where doc -> '$.n' = 3`
- **-> or ->> after another, which reads JSON within the same document**: depends on the statement; here, write one with this path: '$.user.name'.
  `select doc -> '$.user' -> '$.name' as name from events` → `select doc -> '$.user.name' as name from events`
- **-> or ->> after ->>, which reads a string as a document of its own**: depends on the statement; here, write CAST(x ->> '$.a' AS TEXT) -> '$.b' where the field is a string that holds a document, and one path, as in x -> '$.a.b', where it is an object or an array.
  `select doc ->> '$.raw' -> '$.x' as x from events` → `select cast(doc ->> '$.raw' as text) -> '$.x' as x from events`
- **concatenation before -> or ->>, which reads the whole of it as the document**: depends on the statement; here, write parentheses around the operator and its document, or around the concatenation if it gives the document.
  `select 'kind ' || doc -> '$.kind' as v from events`
- **->> as a condition**: depends on the statement; here, write CAST(x ->> '$.a' AS INTEGER) \<> 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) \<> 0.0 for another number, or x ->> '$.a' IS NOT NULL for whether there is a value.
  `select id from events where doc ->> '$.ok'` → `select id from events where cast(doc ->> '$.ok' as integer) <> 0`
- **-> as a condition, whose text SQLite reads as a number, 0 also for 'true'**: depends on the statement; here, write CAST(x ->> '$.a' AS INTEGER) \<> 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) \<> 0.0 for another number, or x ->> '$.a' IS NOT NULL for whether there is a value.
  `select id from events where doc -> '$.n'` → `select id from events where cast(doc ->> '$.n' as integer) <> 0`
- **JSON path that is an integer**: depends on the statement; here, write this path: '$\[0]'.
  `select doc -> 0 as v from events` → `select doc -> '$[0]' as v from events`
- **JSON path that is no string in the statement**: depends on the statement; here, write the path in its text, such as '$.a', and where the application chooses the name, a statement for each name.
  `select doc -> ? as v from events`
- **JSON …**: depends on the statement; here, write this path: '$.kind'.
  `select doc -> 'kind' as kind from events` → `select doc -> '$.kind' as kind from events`
- **json**: depends on the statement; here, write x -> '$', which gives the document without the space between its tokens, or build a document in the application and pass it as a ?.
  `select json(doc) as doc from events` → `select doc -> '$' as doc from events`
- **jsonb, SQLite's own binary form of JSON**: depends on the statement; here, store the document as text, and read it with x -> '$.a'.
  `select jsonb(doc) as doc from events`
- **json\_extract**: depends on the statement; here, write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field, nullif(x -> '$.a', 'null') for the text of an object or an array, or x ->> '$.a' IS NULL.
  `select json_extract(doc, '$.kind') as kind from events` → `select cast(doc ->> '$.kind' as text) as kind from events`
- **json\_extract of several paths**: depends on the statement; here, write an expression for each of them, such as CAST(x ->> '$.a' AS TEXT).
  `select json_extract(doc, '$.kind', '$.n') as v from events`
- **json\_type**: depends on the statement; here, write x -> '$.a' = 'null', x -> '$.a' IN ('true', 'false'), or substr(x -> '$.a', 1, 1) = '\[' for an array, '{' for an object, and '"' for a string.
  `select id from events where json_type(doc, '$.kind') = 'null'` → `select id from events where doc -> '$.kind' = 'null'`
- **json\_array\_length**: depends on the statement; here, write x -> '$.a' = '\[]' for whether the array is empty, and count its elements in the application.
  `select id from events where json_array_length(doc, '$.tags') = 0 and id = 2` → `select id from events where doc -> '$.tags' = '[]' and id = 2`
- **json\_valid or json\_error\_position, for which SQL has nothing else**: depends on the statement; here, check the document in the application before it is written.
  `select id from events where json_valid(doc) = 0`
- **json\_array, json\_object, json\_quote, or json\_pretty, for which SQL has nothing else**: depends on the statement; here, select the values, and build the JSON in the application.
  `select json_object('id', id) as v from events`
- **json\_set, json\_insert, json\_replace, json\_remove, json\_patch, or json\_array\_insert, for which SQL has nothing else**: depends on the statement; here, select the document, change it in the application, and write it whole as a ?, in one transaction.
  `update events set doc = json_set(doc, '$.n', 4) where id = 1`
- **json\_group\_array or json\_group\_object, for which SQL has nothing else**: depends on the statement; here, select the rows, and build the JSON in the application.
  `select json_group_array(id) as ids from events`
- **… as the length of randomblob**: write the length as an integer, such as 16.
  `select hex(randomblob('16')) = ''` → `select hex(randomblob(16)) = ''`
- **division by zero**: write NULL, which SQLite gives.
  `select 1 / 0 as v` → `select null as v`
- **RAISE**: leave it out; only a trigger takes it.
  `select raise(abort, 'x')`
- **randomblob in …**, **timediff**, **char without an argument**: the message says what to write.

<!-- end -->

## Names, literals, and parameters

Write a name bare or in double quotes, and a text in single quotes, with `''` for a quote in it. A name that is a keyword, such as `order`, needs the double quotes. Literals are decimal integers, reals such as `1.5` and `1e3`, texts, blobs such as `x'6162'`, and `NULL`. Comments are free.

A parameter is a plain `?`. Pass one argument for each, in the order of the text, and the same value again where it stands twice. A list in `IN` needs a `?` for each value.

```sql
/* a comment */ select id as "user id" from "users" where name = 'O''Hara';
select -5 as i, 1.5 as r, 1e3 as e, x'6162' as b, null as n;
-- with 'u1', 'u2', 1
select id from users where id in (?, ?) and active = ?;
```

### Write instead

<!-- refused: Names, literals, and parameters -->

- **named parameter**: write ? for it, and pass the values by position.
  `select id from users where id = :id` → `select id from users where id = ?`, with the arguments in the order :id
- **numbered parameter**: write ? for it, and pass the values in the order of the text.
  `select id from users where id = ?1` → `select id from users where id = ?`
- **name in backticks**: write the name bare, or in double quotes.
  `` select `id` from users `` → `select id from users`
- **name in brackets**: write the name bare, or in double quotes.
  `select [id] from users` → `select id from users`
- **single-quoted name**: write the name bare, or in double quotes.
  `select id as 'key' from users` → `select id as "key" from users`
- **empty name**: give it a name.
  `create table "" (id int primary key) strict, without rowid`
- **hex literal**: write it in decimal digits.
  `select id from posts where views = 0x0A` → `select id from posts where views = 10`
- **number with a digit separator**: write it without the \_.
  `select id from posts where views < 1_000` → `select id from posts where views < 1000`
- **integer outside 64 bits**: write a real, such as 9223372036854775808.0, for a REAL, or an integer of 64 bits.
  `select id from posts where views < 9223372036854775808`
- **infinite real number**: write IS NOT NULL for a comparison that every number meets.
  `select id from posts where rating < 1e999` → `select id from posts where rating is not null`
- **number**: write it in decimal digits.
- **the named argument …**: write ? in the statement, and pass the value by position.
- **comment …**: the message says what to write.
- **NUL byte**: leave it out of the statement, and pass such bytes as a blob.
- **invalid UTF-8**: write the statement in UTF-8, and pass other bytes as a blob.
- **space …**: write a plain space, or none.

<!-- end -->

## Types

A value must have the type of its column, when it is stored and when it is compared: `3.0` and not `3` for a `REAL`. Arithmetic mixes integers and reals; a comparison, `IN`, and `UNION` do not. `||` and the text functions take texts, so write `CAST(v AS TEXT)` for a number; `LIKE` takes any type. `NULL` fits everywhere, but equals nothing.

An argument has the type of its Go value: an integer for `INT` and `INTEGER`, a `float64` for `REAL`, a `string` for `TEXT`, a `[]byte` that is not nil for `BLOB`, and nil for `NULL`. Pass 1 or 0 for a `bool`, and a text or a Unix time for a `time.Time`. Only the run finds a wrong type, since the text of a statement does not tell the types of its columns.

```sql
select id from posts where rating >= 4.0;
update posts set rating = 5.0 where id = 1;
-- with 5
update posts set rating = cast(? as real) where id = 2;
select id from posts where rating > cast(views as real);
select title || ': ' || cast(views as text) as label, views + 0.5 as mixed from posts;
```

### Write instead

<!-- refused: Types -->

- **values of several types in …**: the message says what to write.
  `select max(iif(views > 5, 1, 'x')) as v from posts`
- **… in arithmetic**: write a number without quotes, CAST(v AS INTEGER) or CAST(v AS REAL) for a text or a blob, or NULL in place of an operation with NULL, which gives NULL.
  `select id from posts where views + '1' = 11` → `select id from posts where views + 1 = 11`
- **… in a concatenation**: write the text in quotes, or CAST(v AS TEXT), or NULL in place of a concatenation with NULL, which gives NULL.
  `select title || views as v from posts` → `select title || cast(views as text) as v from posts`
- **… compared with …**: give both sides one type: 3.0 for 3 beside a REAL, a number without quotes beside a number, a text in quotes beside a TEXT, an argument of the column's type, or CAST(c AS REAL) or CAST(c AS TEXT) for a column of another type.
  `select id from posts where rating > 3` → `select id from posts where rating > 3.0`
- **… in a call of …**: give each argument the type that the function takes: CAST(v AS TEXT) for a number or a blob in a function of texts, and CAST(v AS INTEGER) or CAST(v AS REAL) for a text in one of numbers.
  `select lower(views) as v from posts` → `select lower(cast(views as text)) as v from posts`
- **… for …**: give a value of the column's type: 3.0 for 3 for a REAL, a number without quotes for an INT, a text in quotes for a TEXT, an argument of that type, or a CAST to it for an expression.
  `update posts set rating = 5 where id = 1` → `update posts set rating = 5.0 where id = 1`
- **… in sum**: give the aggregate numbers, as in sum(CAST(v AS INTEGER)).
  `select sum(title) from posts`
- **… in avg**: give the aggregate numbers, as in avg(CAST(v AS REAL)).
  `select avg(title) from posts` → `select avg(cast(title as real)) from posts`
- **… as an argument**: write a text in quotes, CAST(v AS TEXT) for a number or a blob, and NULL in place of the call for NULL.
  `select lower(5) as v` → `select lower('5') as v`
- **values of several types beside …**, **integers and reals in …**, **text and a blob in a call of instr**, **REAL column as a value of CASE …**: the message says what to write.
- **NULL compared with …**, **argument …, which is NULL, compared with …**: write IS NULL for the rows without a value; a comparison with NULL is true for no row.
- **argument …, for LIMIT, which takes an integer from 0**: pass an integer from 0, or leave LIMIT out for every row.
- **argument …, which is text that …**: pass it as a \[]byte, for a BLOB.
- **argument …, which is a real that is not a number**, **argument …, which has no value**: pass nil, for NULL.
- **argument …, which is an infinite real**: pass a finite number.
- **argument …, which is …, for …**: give a value of the column's type: 3.0 for 3 for a REAL, a number without quotes for an INT, a text in quotes for a TEXT, an argument of that type, or a CAST to it for an expression.
- **argument …, which …**: pass a value of the type that the place takes.
- **argument … of type …**: pass an integer, a float64, a string, a \[]byte, or nil.
- **… in …**: give the values one type with a CAST, or leave the call out.
- **… of type … …**, **real …**, **an alias …**, **blob …**: write a CAST(v AS ...) to the type that the place takes.
- **column of values of several types …**: give the values one type with a CAST.

<!-- end -->

## Limits

SQLite's limits hold: 32,766 parameters in a statement, 2,000 columns in a table or a result, 1,000 levels in an expression, where each `AND` and `OR` of a chain is one, and 1,000,000,000 bytes in a text or a blob. s4ql adds its own: eight tables in a join, 500 `SELECT`s in a compound, and 100 open parentheses. A statement that sorts or groups more than `Options.SpoolLimit`, 1 GiB by default, fails with `s4ql.ErrSpoolLimit`.

### Write instead

<!-- refused: Limits -->

- **WHERE deeper than SQLite's limit**: write IN for a long OR of one column, or run it as several statements in one transaction.
- **ORDER BY record over the length limit …**: leave a long column out of the ORDER BY and the select list, and read it by the primary key.
- **UNION of more than 999 columns**, **count(DISTINCT) of a value over the length limit**: the message says what to write.
- **parentheses deeper than 100**: leave out the ones that change nothing.
- **parameter beyond SQLite's limit**, **text longer than SQLite's limit**, **statement beyond a limit of the parser**, **more than …**: make it smaller, or run it as several statements in one transaction.
- **the …, whose statement in the cache is longer than the length limit**: make the statement that creates it smaller.
- **the column … of the table …, for which …**: make the statement that adds the column smaller, such as its DEFAULT.
- **expression deeper than SQLite's limit**: compute a part of it in the application, or write it with fewer levels.
- **index beyond SQLite's limit**: leave out the last columns.
- **grouping record over the length limit …**: leave a long column out of the GROUP BY, and read it by the primary key.

<!-- end -->
