# The dialect

s4ql runs a part of SQLite's SQL. For a statement in that part it gives the answer of SQLite 3.55.0, or an error where it is stricter, as for a division by zero. It refuses every other statement before running it, with an error that matches `s4ql.ErrNotSupported`. SQLite's own errors, such as that of a broken `UNIQUE` or of a syntax error, stay SQLite's.

A refusal names the form and, where one place in the text shows it, the offset of that place in bytes:

```text
s4ql: not supported: BETWEEN (at offset 27)
```

Each section says what runs, and then lists the forms that are refused by the names that the messages have, with a statement that is refused. In a name, … stands for a part that comes from the statement or its tables. The lists are written from the code.

## The tables of the examples

The examples run on these tables. A comment such as `-- with 1, 'a'` gives the arguments of the statement after it, and `-- with id = 1` gives them by name.

<!-- tables -->

```sql
create table users (id text primary key, name text not null, email text, active int not null, score real, avatar blob, created text not null, age int) strict, without rowid;
create table posts (id int primary key, user_id text not null, title text not null, views int not null, rating real, parent int) strict, without rowid;
create table tags (id int primary key, post_id int not null, tag text not null) strict, without rowid;
create table events (id int primary key, doc text not null) strict, without rowid;
create table likes (id int primary key, user_id text not null references users (id) on update cascade) strict, without rowid;
create table codes (id int primary key, code text not null, label text unique) strict, without rowid;
create index posts_user on posts (user_id);
create index users_email on users (email);
create unique index codes_code on codes (code);
create table uses (id int primary key, code text not null references codes (code)) strict, without rowid;
```

<!-- end -->

## Statements

s4ql runs `SELECT`, `INSERT`, `UPDATE`, `DELETE`, `CREATE TABLE`, `ALTER TABLE`, `DROP TABLE`, `CREATE INDEX`, and `DROP INDEX`. `WITH` can stand before a `SELECT` and before an `INSERT` of the rows of one.

`Exec` takes several statements, separated by semicolons, and runs them one after another. Arguments by position go to the statements in order, and an argument by name goes to every statement that has the name. `Query` and `Prepare` take one statement.

Transactions come from `database/sql`, not from SQL. A statement outside one is a transaction of its own, also in a text of several statements. One write transaction runs at a time, and it can change tables as well as rows. While the rows of a query of a transaction are open, the transaction takes no other statement.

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

### Refused

<!-- refused: Statements -->

- BEGIN: `begin immediate`
- COMMIT: `commit`
- ROLLBACK: `rollback`
- SAVEPOINT: `savepoint s`
- RELEASE: `release s`
- second statement: `select 1; select 2`
- EXPLAIN: `explain select id from users`
- EXPLAIN QUERY PLAN: `explain query plan select id from users`
- PRAGMA: `pragma journal_mode = wal`
- PRAGMA …: `pragma table_info (users)`
- VACUUM: `vacuum`
- ANALYZE: `analyze`
- REINDEX: `reindex`
- ATTACH: `attach ':memory:' as x`
- DETACH: `detach x`
- statement
- a text that holds no statement
- PRAGMA value
- a statement that reads on a connection whose rows of an earlier query are open
- a statement while the rows of a query of a transaction on its connection are open
- a transaction that begins on a connection whose rows of an earlier query are open
- LastInsertId
- the isolation level …
- a commit while the rows of a query of the transaction are read, so the transaction is rolled back and not committed

<!-- end -->

## Tables and indexes

Every table is `STRICT, WITHOUT ROWID` and has a primary key of one or more columns. The types are `INT`, `INTEGER`, `REAL`, `TEXT`, and `BLOB`. A column can be `NOT NULL` and `UNIQUE`, and can have a `DEFAULT`: a literal, `CURRENT_TIMESTAMP`, `CURRENT_DATE`, `CURRENT_TIME`, or an expression in parentheses. Nothing numbers the rows, not even for `INTEGER PRIMARY KEY`: an `INSERT` without the key, into a table whose key has no `DEFAULT`, fails.

If SQLite reaches a second primary key, s4ql gives its error, as in `table "notes" has more than one primary key`. In the refusal example below, SQLite stops earlier because the first key names a missing column.

A foreign key is `REFERENCES p (id)` on a column, or `FOREIGN KEY (a, b) REFERENCES p (x, y)` after the columns. It takes `ON DELETE CASCADE`, `ON DELETE SET NULL`, and `ON UPDATE CASCADE`; without an action, or with `NO ACTION`, a change that leaves a row without its parent fails. It is always enforced, at the end of each statement. It references the table itself or one that exists, by the columns of its primary key, of a `UNIQUE`, or of a unique index, and each column has the type of the one that it references.

An index, unique or not, is on up to 250 columns, each `ASC` or `DESC`.

`ALTER TABLE` has four forms:

- **`ADD COLUMN`** adds a column after the last one, with a type and, if wanted, `NOT NULL`, `DEFAULT`, and `REFERENCES`. On a table with rows, the default is a literal, and a `NOT NULL` column has one other than `NULL`.
- **`DROP COLUMN`** drops a column with the `REFERENCES` written on it. A column of the primary key, an index, a `UNIQUE`, or a `FOREIGN KEY` after the columns cannot be dropped, nor can one that a foreign key references.
- **`RENAME COLUMN a TO b`** and **`RENAME TO t`** change names. Indexes, constraints, and the foreign keys of other tables follow.

`sqlite_master` lists the tables and indexes, in the columns `type`, `name`, and `tbl_name`. A `SELECT`, a join, and a subquery read it as a table whose key is `name`.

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
create table follows (follower text references users (id) on delete cascade on update cascade, followed text references users (id) on delete cascade, primary key (follower, followed)) strict, without rowid;
create table replies (post_id int, n int, answers_n int, primary key (post_id, n), foreign key (post_id, answers_n) references replies (post_id, n) on delete cascade) strict, without rowid;
create index if not exists posts_rank on posts (user_id, views desc);
create unique index tags_unique on tags (post_id, tag);
alter table users add column plan text not null default 'free';
alter table users drop column avatar;
alter table posts rename column views to hits;
alter table tags rename to labels;
select name from sqlite_master where type = 'index' and tbl_name = 'posts' order by name;
select exists (select 1 from sqlite_master where type = 'table' and name = 'notes') as found;
drop index if exists posts_rank;
drop table if exists follows;
```

### Refused

<!-- refused: Tables and indexes -->

- table without STRICT and WITHOUT ROWID: `create table notes (id text primary key, body text)`
- table without STRICT: `create table notes (id text primary key, body text) without rowid`
- table without WITHOUT ROWID: `create table notes (id text primary key, body text) strict`
- table without PRIMARY KEY: `create table notes (body text) strict`
- AUTOINCREMENT: `create table notes (id integer primary key autoincrement, body text) strict`
- column type other than INT, INTEGER, REAL, TEXT, or BLOB: `create table notes (id int primary key, title varchar(255), done boolean) strict, without rowid`
- column without a type: `create table notes (id primary key) strict, without rowid`
- CHECK: `create table notes (id int primary key, n int check (n > 0)) strict, without rowid`
- table constraint: `create table notes (id int primary key, n int, check (n > 0)) strict, without rowid`
- REFERENCES without the columns of the parent: `create table notes (id int primary key, u text references users) strict, without rowid`
- MATCH: `create table notes (id int primary key, u text references users (id) match full) strict, without rowid`
- ON DELETE RESTRICT: `create table notes (id int primary key, u text references users (id) on delete restrict) strict, without rowid`
- ON DELETE SET DEFAULT: `create table notes (id int primary key, u text references users (id) on delete set default) strict, without rowid`
- ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY: `create table notes (id int primary key, u text not null references users (id) on delete set null) strict, without rowid`
- second ON … of a FOREIGN KEY: `create table notes (id int primary key, u text references users (id) on delete set null on delete cascade) strict, without rowid`
- ON UPDATE …: `create table notes (id int primary key, u text references users (id) on update set null) strict, without rowid`
- ON INSERT of a FOREIGN KEY: `create table notes (id int primary key, u text references users (id) on insert cascade) strict, without rowid`
- DEFERRABLE INITIALLY DEFERRED: `create table notes (id int primary key, u text references users (id) deferrable initially deferred) strict, without rowid`
- DEFERRABLE without INITIALLY DEFERRED: `create table notes (id int primary key, u text references users (id) deferrable) strict, without rowid`
- NOT DEFERRABLE: `create table notes (id int primary key, u text references users (id) not deferrable) strict, without rowid`
- CONSTRAINT name of a FOREIGN KEY: `create table notes (id int primary key, u text constraint fk references users (id)) strict, without rowid`
- FOREIGN KEY to the table …, which does not exist: `create table notes (id int primary key, u text references people (id)) strict, without rowid`
- FOREIGN KEY to the column …, which the table … does not have: `create table notes (id int primary key, u text references users (key)) strict, without rowid`
- FOREIGN KEY from the column … of the type … to … of the type …: `create table notes (id int primary key, u int references users (id)) strict, without rowid`
- FOREIGN KEY to columns of the table … that are not unique together: `create table notes (id int primary key, n int references posts (views)) strict, without rowid`
- CONSTRAINT name: `create table notes (id int constraint pk primary key) strict, without rowid`
- NULL constraint: `create table notes (id int primary key, s text null) strict, without rowid`
- NULL or NOT NULL constraint: `create table notes (id int primary key, b int not null not null) strict, without rowid`
- ASC or DESC: `create table notes (id int primary key desc) strict, without rowid`
- generated column: `create table notes (id int primary key, b int as (id + 1)) strict, without rowid`
- CREATE TABLE AS: `create table notes as select id from users`
- CREATE TRIGGER: `create trigger tr after update on posts begin update posts set views = 0 where id = new.id; end`
- CREATE VIEW: `create view v as select id from users where active = 1`
- CREATE VIRTUAL TABLE: `create virtual table f using fts5(body)`
- DROP …: `drop view if exists v`
- DROP TABLE of a table that a FOREIGN KEY references: `drop table users`
- DROP INDEX of the unique index of the columns that a FOREIGN KEY of … references: `drop index codes_code`
- TEMP: `create temp table notes (id int primary key) strict, without rowid`
- table option: `create table notes (id int primary key) strict, strict, without rowid`
- empty table option: `create table notes (id int primary key) , strict, without rowid`
- bare name IF after IF NOT EXISTS: `create table if not exists if (id int primary key) strict, without rowid`
- reserved table name: `create table s4ql_notes (id int primary key) strict, without rowid`
- reserved index name: `create index sqlite_i on posts (views)`
- index on an expression: `create index i on users (lower(email))`
- partial index: `create index i on posts (views) where views > 0`
- DEFAULT of another type than its column: `create table notes (id int primary key, price real not null default 0) strict, without rowid`
- name after DEFAULT: `create table notes (id int primary key, s text default active) strict, without rowid`
- second DEFAULT: `create table notes (id int primary key, b int default 1 default 2) strict, without rowid`
- AND in a DEFAULT: `create table notes (id int primary key, b int default (1 and 1)) strict, without rowid`
- comparison in a DEFAULT: `create table notes (id int primary key, b int default (1 = 1)) strict, without rowid`
- -> or ->> in a DEFAULT: `create table notes (id int primary key, a text default ('{}' -> '$.a')) strict, without rowid`
- function of JSON in a DEFAULT: `create table notes (id int primary key, a text default (json_extract('{"a":1}', '$.a'))) strict, without rowid`
- ALTER TABLE ADD CHECK: `alter table posts add check (views > 0)`
- ALTER TABLE ALTER COLUMN DROP NOT NULL: `alter table posts alter column views drop not null`
- ALTER TABLE ALTER COLUMN SET NOT NULL: `alter table posts alter column rating set not null`
- ALTER TABLE DROP CONSTRAINT: `alter table posts drop constraint c`
- ALTER TABLE DROP COLUMN of the column …, which an index holds: `alter table posts drop column user_id`
- ALTER TABLE DROP COLUMN of the column …, which a … of the table holds: `alter table codes drop column label`
- ALTER TABLE DROP COLUMN of the column …, which a FOREIGN KEY of … references: `alter table codes drop column code`
- new name of a column that is a keyword: `alter table posts rename column views to current_date`
- CONSTRAINT name of a PRIMARY KEY: `create table notes (id int, constraint pk primary key (id)) strict, without rowid`
- CONSTRAINT name of a UNIQUE: `create table notes (id int primary key, b int, constraint u unique (b)) strict, without rowid`
- DEFAULT of values of several types: `create table notes (id int primary key, r real default (coalesce(null, 1, 1.5))) strict, without rowid`
- PRIMARY KEY on the columns of a UNIQUE: `create table notes (a int, unique (a), primary key (a)) strict, without rowid`
- UNIQUE INDEX on an expression: `create unique index i on users (lower(email))`
- partial UNIQUE INDEX: `create unique index i on users (email) where active = 1`
- UNIQUE on the columns of the PRIMARY KEY: `create table notes (id int primary key, unique (id)) strict, without rowid`
- UNIQUE on an added column: `alter table posts add column slug text unique`
- column named twice in a PRIMARY KEY: `create table notes (id int, primary key (id, id)) strict, without rowid`
- column named twice in a UNIQUE: `create table notes (id int primary key, a int, unique (a, a)) strict, without rowid`
- ON CONFLICT clause: `create table notes (id int primary key on conflict replace) strict, without rowid`
- join in DEFAULT: `create table notes (id int primary key, n int default ((select p.id from posts as p join tags as t on t.id = p.id))) strict, without rowid`
- OR in a DEFAULT: `create table notes (id int primary key, b int default (1 or 0)) strict, without rowid`
- LIKE in a DEFAULT: `create table notes (id int primary key, b int default ('a' like 'b')) strict, without rowid`
- parentheses around a column of a PRIMARY KEY: `create table notes (a int, primary key ((a))) strict, without rowid`
- parentheses around a column of a UNIQUE: `create table notes (a int primary key, b int, unique ((b))) strict, without rowid`
- second PRIMARY KEY: `create table notes (id int, primary key (missing), primary key (id)) strict, without rowid`
- second UNIQUE on the same columns: `create table notes (id int primary key, b int unique, unique (b)) strict, without rowid`
- COLLATE … in a …: `create table notes (a text, primary key (a collate nocase)) strict, without rowid`
- COLLATE in a UNIQUE INDEX: `create unique index i on users (name collate nocase)`
- ASC in a …: `create table notes (id int, primary key (id asc)) strict, without rowid`
- DESC in a …: `create table notes (id int, primary key (id desc)) strict, without rowid`
- ON CONFLICT … in a …: `create table notes (id int, primary key (id) on conflict replace) strict, without rowid`
- TRUE or FALSE in a …: `create table notes (id int, primary key (true)) strict, without rowid`
- expression in a …: `create table notes (id int, primary key (id + 1)) strict, without rowid`
- single-quoted name in a …: `create table notes (id int, primary key ('id')) strict, without rowid`
- REFERENCES
- foreign key action
- DEFERRABLE
- ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column
- ON UPDATE CASCADE of two FOREIGN KEYs that give the column … the values of … and … of the table …
- column named twice in a FOREIGN KEY
- FOREIGN KEY to the column …, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL
- CREATE TABLE
- module argument
- CREATE INDEX
- aggregate in a DEFAULT
- subquery in a DEFAULT
- function that a DEFAULT does not take
- DEFAULT of more than 10,000 literals, operators, and calls
- DEFAULT
- ALTER TABLE
- ALTER COLUMN
- RENAME COLUMN
- RENAME TO
- ADD CHECK
- ADD COLUMN
- PRIMARY KEY
- UNIQUE
- column name
- DROP
- the column …, whose default is a CAST, on the table …, which has rows
- the column …, which only a table without rows takes, on the table …, whose rows the transaction deleted
- comparison of values of several types in a DEFAULT
- COLLATE in a …

<!-- end -->

## INSERT, UPDATE, and DELETE

`INSERT` takes one or more rows of `VALUES`, whose values can be expressions, or the rows of any `SELECT` that runs on its own. The `SELECT` runs whole before the first row is written, and its result columns go to the columns by position. A `WITH` can stand before the `INSERT` or before the `SELECT`.

`ON CONFLICT DO NOTHING` skips a row that meets another on the primary key or on other unique columns. `ON CONFLICT (...)` names the columns of the primary key, of a `UNIQUE`, or of a unique index as its target, which `DO NOTHING` can leave out and `DO UPDATE` cannot. In `DO UPDATE`, `excluded.c` is the new value of `c`, and the `WHERE` takes conditions joined by `AND`, without `OR` and subqueries. Right after the `FROM` of a `SELECT`, SQLite's grammar reads the `ON` as that of a join. So `WHERE true` is supported in the `SELECT` of an `INSERT`, and nowhere else.

`UPDATE` and `DELETE` write one table, without an alias or a join. Outside a subquery, `WHERE` and `SET` name its columns without the table. The `WHERE` takes the conditions and subqueries of a `SELECT`. `SET` takes expressions, and a scalar subquery as the whole value of a column. A subquery that names columns of the updated row reads another table than the updated one. `VALUES` takes no subquery. In both, a condition stands only inside `CASE` or `iif`.

All three take `RETURNING`, with columns, `*`, and expressions, but without subqueries. Its rows come in the order in which the statement names them: that of `VALUES`, that of the `SELECT` of an `INSERT`, and that of the primary key as it was before an `UPDATE` or a `DELETE`. So the `SELECT` of an `INSERT` with `RETURNING` needs an `ORDER BY` as one that runs alone does. With `ON CONFLICT`, it needs one where two of its rows can meet the same row of the table.

```sql
insert into tags (id, post_id, tag) values (1, 2, 'db') on conflict (id) do update set post_id = excluded.post_id, tag = excluded.tag;
insert into tags (id, post_id, tag) values (1, 2, 'x'), (4, 2, 'y') on conflict do nothing returning id;
insert into tags values (1, 2, 'sql') on conflict (id) do update set tag = tag || ',' || excluded.tag where tag <> excluded.tag;
insert into tags (id, post_id, tag) select id + 100, id, 'popular' from posts where views > 5;
insert into tags (id, post_id, tag) select id, id, lower(title) from posts where true on conflict (id) do nothing;
with top as (select id from posts order by views desc, id limit 3) insert into tags (id, post_id, tag) select id + 200, id, 'top' from top order by id returning id;
-- with ' Eve '
insert into users (id, name, active, created) values (lower(hex(randomblob(16))), trim(?), 1, current_timestamp);
-- with 1
update posts set views = views + 1, rating = null where id = ? returning id, views, views > 10 as popular;
update posts set title = upper(title) where user_id in (select id from users where active = 1);
update users set age = (select count(*) from posts where posts.user_id = users.id) where id = 'u1';
delete from posts where rating is null and views < (select max(views) from posts) returning *;
```

### Refused

<!-- refused: INSERT, UPDATE, and DELETE -->

- INSERT OR IGNORE: `insert or ignore into tags (id, post_id, tag) values (1, 9, 'x')`
- INSERT OR REPLACE: `insert or replace into tags (id, post_id, tag) values (1, 9, 'x')`
- REPLACE: `replace into tags (id, post_id, tag) values (1, 9, 'x')`
- INSERT OR ABORT: `insert or abort into tags (id, post_id, tag) values (9, 9, 'x')`
- INSERT OR FAIL: `insert or fail into tags (id, post_id, tag) values (9, 9, 'x')`
- INSERT OR ROLLBACK: `insert or rollback into tags (id, post_id, tag) values (9, 9, 'x')`
- INSERT OR IGNORE with ON CONFLICT: `insert or ignore into tags values (1, 1, 'x') on conflict (id) do nothing`
- INSERT OR REPLACE with ON CONFLICT: `insert or replace into tags values (1, 1, 'x') on conflict (id) do nothing`
- INSERT OR FAIL with ON CONFLICT DO UPDATE: `insert or fail into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x'`
- REPLACE with ON CONFLICT: `replace into tags values (1, 1, 'x') on conflict (id) do nothing`
- WHERE TRUE beside a result column named true: `insert into tags (id, post_id, tag) select id + 100 as true, id, title from posts where true`
- DEFAULT VALUES: `insert into tags default values`
- UPDATE OR: `update or ignore tags set post_id = 5 where id = 1`
- FROM clause: `update posts set views = 0 from users where users.id = posts.user_id and users.active = 1`
- WITH clause: `with x as (select id from users where active = 0) delete from posts where user_id in (select id from x)`
- SET of a list of columns: `update posts set (views, title) = (1, 'x') where id = 1`
- column named twice: `update tags set tag = 'x', tag = 'y' where id = 1`
- conflict target other than a column: `insert into tags values (1, 1, 'x') on conflict (id + 0) do nothing`
- WHERE of a conflict target: `insert into tags values (1, 1, 'x') on conflict (id) where id > 0 do nothing`
- assignment to a column of the conflict target: `insert into tags values (1, 5, 'x') on conflict (id) do update set id = excluded.id, tag = excluded.tag`
- second ON CONFLICT clause: `insert into tags values (1, 1, 'x') on conflict (id) do nothing on conflict (id) do nothing`
- DO UPDATE without a conflict target: `insert into tags values (1, 1, 'x') on conflict do update set tag = 'x'`
- ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet: `insert into codes (id, code) select views, title from posts where true on conflict (id) do nothing`
- ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY: `insert into codes (id, code) select views, title from posts where true order by views on conflict (id) do nothing`
- OR in DO UPDATE: `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x' where tag = 'a' or post_id = 1`
- alias without AS in RETURNING: `update posts set views = 1 where id = 1 returning id n`
- alias: `delete from posts as p where p.id = 1`
- aggregate in VALUES: `insert into tags values (1, max(1), 'x')`
- UPDATE of several rows of the table … where ON UPDATE CASCADE from one of them changes the primary key of another before the UPDATE comes to it
- column list
- RETURNING clause
- row of VALUES
- assignment
- WHERE TRUE on a table with a column named true
- SET beyond SQLite's limit
- INSERT of a SELECT that reads a table whose rows ON UPDATE CASCADE of its DO UPDATE changes
- INSERT
- UPDATE
- DELETE
- \* of a table in RETURNING

<!-- end -->

## The select list

A result column is a column, `*`, `t.*`, or an expression. A single condition is a value too: a comparison, `IS NULL`, `IN` of a list, `LIKE`, or `EXISTS` gives 1, 0, or `NULL`. `AND` and `OR` give no value. A scalar subquery can be a whole result column, not a part of an expression; see [Subqueries](#subqueries).

An alias needs `AS`. `GROUP BY` and `ORDER BY` can name it, alone and not inside an expression; `WHERE` and `HAVING` cannot.

`DISTINCT` gives each different row once, from one table or a join. It stands without aggregates, window functions, and `GROUP BY`. A `SELECT` without `FROM` gives one row.

```sql
select * from users order by id;
select u.*, u.name || ' <' || coalesce(u.email, '') || '>' as label from users as u order by u.id;
select id, age > 30 as older, email is null as hidden, name like 'a%' as a, id in ('u1', 'u2') as listed, exists (select id from tags) as tagged from users order by id;
select id, case when active = 1 and age > 30 then 1 else 0 end as senior from users order by id;
select distinct user_id from posts order by user_id;
select distinct u.id, u.name from users as u join posts as p on p.user_id = u.id order by u.id;
-- with 2
select 1 as one, ? + 1 as three;
```

### Refused

<!-- refused: The select list -->

- \* of sqlite\_master: `select * from sqlite_master`
- column … of sqlite\_master: `select sql from sqlite_master`
- alias without AS: `select name n from users`
- alias in WHERE: `select id, lower(name) as n from users where n = 'ann'`
- alias in HAVING: `select age + 1 as a, count(*) from users group by age having max(a) > 10`
- alias in an expression of …: `select age + 1 as a, count(*) from users group by age order by max(a), age`
- DISTINCT with GROUP BY: `select distinct user_id from posts group by user_id`
- DISTINCT with GROUP BY that the select list does not repeat: `select distinct count(*) as n from posts group by user_id`
- DISTINCT with an aggregate: `select distinct count(*) as n from posts`
- DISTINCT with randomblob: `select distinct hex(randomblob(2)) as v from posts`
- DISTINCT with a window function: `select distinct count(*) over () as n from posts`
- DISTINCT with row\_number: `select distinct views, row_number() over (order by id) as n from posts`
- DISTINCT with row\_number and GROUP BY: `select distinct user_id, row_number() over (partition by user_id order by user_id) as n from posts group by user_id`
- sqlite\_schema before a column beside sqlite\_master
- alias in ON
- alias in GROUP BY
- alias in ORDER BY
- DISTINCT or ALL
- DISTINCT with a window function beside an aggregate
- SELECT
- column
- result column

<!-- end -->

## FROM and joins

`FROM` holds a table, a subquery, or a common table expression, or a join of up to eight of them. The joins are `JOIN`, `INNER JOIN`, `CROSS JOIN`, and `LEFT JOIN`, in any mix, each with `ON`. A join stands in a `SELECT` and in the subquery of `IN`, not in that of a comparison or of `EXISTS`.

s4ql reads the tables in the order of the text and looks up the rows of each later one. So a condition must set, by `=`, the first column of the later table's primary key or of one of its indexes to a column of an earlier table or to a value without a column, such as a literal, a parameter, or a scalar subquery. The condition stands in `ON` or, for an inner join, in `WHERE`. Any further condition may follow.

A later subquery or common table expression needs such an `=` too. Where it only filters one table, as `SELECT id, title FROM posts WHERE views > 5` does, a column of that table must again be the first of a key or an index there. Where it groups, sorts, or joins, any of its columns will do. One that gives a single row, such as `SELECT count(*) FROM posts`, needs no `=`.

```sql
select p.id, u.name from posts as p join users as u on u.id = p.user_id where u.active = 1 order by p.id;
select u.name, p.title from users as u left join posts as p on p.user_id = u.id and p.views > 5 order by u.id, p.id;
select u.id from users as u left join posts as p on p.user_id = u.id where p.id is null order by u.id;
select p.id, parent.title as parent_title from posts as p left join posts as parent on parent.id = p.parent order by p.id;
create index tags_post on tags (post_id);
select u.name, p.title, t.tag from users as u join posts as p on p.user_id = u.id join tags as t on t.post_id = p.id order by u.id, p.id, t.id;
select id, title from (select id, title from posts where views > 5) as popular order by id;
select u.name, c.n from users as u left join (select user_id, count(*) as n from posts group by user_id) as c on c.user_id = u.id order by u.id;
select u.id, c.n from users as u cross join (select count(*) as n from posts) as c on 1 = 1 order by u.id;
```

### Refused

<!-- refused: FROM and joins -->

- schema name before …: `select name from main.sqlite_master`
- sqlite\_schema: `select name from sqlite_schema`
- sqlite\_temp\_master: `select name from sqlite_temp_master`
- sqlite\_temp\_schema: `select name from sqlite_temp_schema`
- sqlite\_sequence: `select name from sqlite_sequence`
- pragma\_…: `select name from pragma_table_list`
- name of a virtual table of SQLite: `select * from pragma_database_list`
- comma join: `select p.id, u.name from posts as p, users as u where u.id = p.user_id`
- USING clause: `select posts.id, tag from posts join tags using (id)`
- NATURAL join: `select id, title, tag from posts natural join tags`
- RIGHT join: `select u.id, p.title from posts as p right join users as u on p.user_id = u.id`
- FULL join: `select u.id as u, p.id as p from posts as p full join users as u on p.user_id = u.id`
- join without ON: `select p.id, u.name from posts as p cross join users as u where u.id = p.user_id`
- join without a lookup on …: `select p.id, q.id as q from posts as p join posts as q on q.views = p.views order by p.id, q.id`
- left join without a lookup on …: `select p.id, q.id as q from posts as p left join posts as q on q.views = p.views order by p.id, q.id`
- ON that names …, a table after its join: `select p.id from posts as p join users as u on u.id = t.tag join tags as t on t.id = p.id`
- join in parentheses: `select p.id from (posts as p join users as u on u.id = p.user_id)`
- join operator: `select p.id from posts as p outer join users as u on u.id = p.user_id`
- combination of join operators: `select p.id from posts as p inner left join users as u on u.id = p.user_id`
- ON clause: `select id from users on id = 'u1'`
- INDEXED BY: `select id from posts indexed by posts_user where user_id = 'u1'`
- NOT INDEXED: `select id from posts not indexed where user_id = 'u1'`
- table-valued function: `select value from generate_series(1, 2)`
- json\_each or json\_tree: `select value from json_each('[1,2]')`
- schema name: `select id from main.users`
- RIGHT join after another join
- ON of a left join that names …, a table after its join
- LEFT JOIN of a join in parentheses
- join of more than 8 tables
- join
- table
- subquery in FROM
- \* over a table and a CTE or a subquery in FROM that are both named …

<!-- end -->

## Conditions

`WHERE`, `ON`, and `HAVING` take `=`, `<>`, `<`, `<=`, `>`, `>=`, `IS NULL`, `IS NOT NULL`, `IN`, `NOT IN`, `LIKE`, and `NOT LIKE`, joined by `AND`, `OR`, and parentheses. `WHERE` and `ON` also take `EXISTS` and `NOT EXISTS`. Either side of a comparison can be a column, a literal, a parameter, or an expression, and both sides must have one type. `IS NULL` tests a column, a parameter, a scalar subquery, or a field of [JSON](#expressions-and-functions), and in `HAVING` an aggregate; as a result column it tests any expression. A value alone, such as `active`, is no condition.

`=` tells upper case from lower. `LIKE` ignores the case of ASCII letters, takes values of any type, and takes an `ESCAPE` character.

A `WHERE` finds rows by the primary key or an index through `=`, `IS NULL`, one `IN` of a list, and a range on its first columns, joined by `AND`. `OR`, `NOT IN`, `IN` of a subquery, `LIKE`, and an expression over a column only filter the rows that the other conditions find, or else the whole table.

```sql
select id from users where active = 1 and (age > 30 or age is null) and email is not null order by id;
select id from posts where views >= 5 and views <= 20 order by id;
select id from posts where user_id in ('u1', 'u2') and id not in (3, 4) order by id;
select id from users where lower(name) = lower('BOB') order by id;
-- with '%50\%%'
select id from posts where title like ? escape '\' order by id;
-- with parent = 1
select id from posts where parent = :parent or parent is null and :parent is null order by id;
```

### Refused

<!-- refused: Conditions -->

- COLLATE: `select id from users where name = 'ann' collate nocase`
- TRUE or FALSE: `select id from users where active = true`
- BETWEEN: `select id from posts where views between 5 and 20`
- BETWEEN in a condition of CASE or iif: `select case when views between 5 and 20 then 'x' else 'y' end as v from posts`
- NOT BETWEEN in a condition of CASE or iif: `select iif(views not between 5 and 20, 'x', 'y') as v from posts`
- LIKE in a condition of CASE or iif: `select iif(name like 'a%', 'x', 'y') as v from users`
- NOT in a condition of CASE or iif: `select iif(not active = 1, 'x', 'y') as v from users`
- OR in a condition of CASE or iif: `select iif(views = 1 or views = 2, 'x', 'y') as v from posts`
- literal before IS in a condition of CASE or iif: `select iif(1 is null, 'x', 'y') as v from posts`
- condition of CASE or iif without a comparison: `select iif(active, 'x', 'y') as v from users`
- TRUE or FALSE as a condition of CASE or iif: `select iif(true, 'x', 'y') as v from users`
- NOT operator: `select id from posts where not (views = 10 or rating is null)`
- IS with a value other than NULL: `select id from users where age is not 30`
- IS DISTINCT FROM: `select id from users where age is not distinct from 30`
- NULL test: `select id from users where email notnull`
- value before IS: `select id from users where null is null`
- column reference: `select id from users where active`
- literal: `select id from users where 1`
- parameter: `select id from users where ?`
- function call: `select id from users where lower(name) is null`
- unary operator: `select id from posts where -views`
- AND as a value: `select id, active = 1 and age > 30 as v from users`
- OR as a value: `select id, active = 1 or age > 30 as v from users`
- OR as an operand: `select id from users where (age = 30 or active = 1) = 1`
- OR in SET: `update users set active = (age = 30 or age is null)`
- OR in VALUES: `insert into posts values (9, 'u1', 'x', 1 = 1 or 2 = 2, null, null)`
- comparison as an operand: `select sum(active = 1) as n from users`
- IN as an operand: `select id from users where (id in ('u1', 'u2')) = 1`
- EXISTS as an operand: `select id, exists (select id from posts) + 1 as n from users`
- EXISTS in a sort key: `select count(*) as n from users group by exists (select id from posts where user_id = users.id)`
- EXISTS in SET: `update users set active = exists (select id from posts where views > 5) where id = 'u1'`
- EXISTS in DO UPDATE: `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x' where exists (select id from posts)`
- EXISTS in HAVING: `select user_id, count(*) as n from posts group by user_id having exists (select id from tags)`
- EXISTS in an expression: `update users set active = iif(exists (select id from posts), 1, 0)`
- NOT EXISTS in DO UPDATE: `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x' where not exists (select id from posts)`
- NOT EXISTS in HAVING: `select user_id, count(*) as n from posts group by user_id having not exists (select id from tags)`
- LIKE in SET: `update users set active = name like 'a%'`
- LIKE in VALUES: `insert into posts values (9, 'u1', 'x', 'a' like 'b', null, null)`
- GLOB: `select id from users where name glob 'A*'`
- NOT GLOB: `select id from users where name not glob 'A*'`
- REGEXP: `select id from users where name regexp 'A'`
- NOT REGEXP: `select id from users where name not regexp 'A'`
- MATCH operator: `select id from users where name match 'A'`
- NOT MATCH operator: `select id from users where name not match 'A'`
- function like: `select id from users where like('a%', name)`
- row value: `select id from posts where (views, id) > (3, 2)`
- empty IN list: `select id from users where id in ()`
- WHERE without FROM: `select 1 as v where 1 = 1`
- IN: `update users set active = name in ('Ann', 'bob')`
- IS: `update users set active = email is null where id = 'u1'`
- CASE
- CAST
- condition as a value of CASE or a function
- value of a condition in parentheses
- EXISTS
- LIKE as an operand
- LIKE
- LIKE tested for NULL
- COLLATE beside LIKE
- row value before IN
- WHERE clause
- WHEN

<!-- end -->

## Subqueries

A subquery stands in a condition, in one of three forms, or is a whole result column. None can hold another subquery.

- **`v = (SELECT ...)`**, with any comparison, in `WHERE` and `ON`: one column, or one expression of aggregates, from one table. More than one row is an error, which matches `s4ql.ErrSubqueryRows`, and no row is `NULL`. Such a subquery can also be a whole result column, or the whole value of a column in `SET`.
- **`v IN (SELECT ...)`** and `NOT IN`, in `WHERE`, `ON`, and `HAVING`: one column of a `SELECT`, also with joins and `GROUP BY`. As in SQLite, `NOT IN` holds for no row if the subquery gives a `NULL`.
- **`EXISTS (SELECT ...)`** and `NOT EXISTS`, in `WHERE` and `ON`: any columns or values, from one table. `EXISTS` can also be a whole result column.

A subquery can name columns of the statement around it, and then runs once for each row. It cannot in `HAVING`, nor in the select list beside an aggregate, `GROUP BY`, or `DISTINCT`.

```sql
select id, title from posts where user_id = (select id from users where email = 'ann@x') order by id;
select id from posts where views = (select max(views) from posts) order by id;
select id from tags where post_id = (select id from posts order by views desc, id limit 1) order by id;
select id from users where id in (select user_id from posts where views > 5) order by id;
select id from posts where id not in (select parent from posts where parent is not null) order by id;
select id from users where id in (select p.user_id from tags as t join posts as p on p.id = t.post_id group by p.user_id having count(*) > 1) order by id;
select id from users where exists (select 1 from tags where tag = 'go') order by id;
select id from users where not exists (select 1 from posts where posts.user_id = users.id) order by id;
select id from posts as p where views = (select max(q.views) from posts as q where q.user_id = p.user_id) order by id;
select id, name, (select count(*) from posts where posts.user_id = users.id) as posts from users order by posts desc, id;
```

### Refused

<!-- refused: Subqueries -->

- alias in a subquery: `select id from users where exists (select id as n from posts)`
- \* and another result column: `select id from posts where user_id = (select *, id from users)`
- \* of a table: `select id from users where exists (select posts.* from posts where views > 5)`
- SELECT without FROM: `select id from users where exists (select 1)`
- result column other than a column or \*: `select id from posts where views = (select age - 26 from users where id = 'u1')`
- join in UPDATE: `update posts set views = 0 where id = (select p.id from posts as p join tags as t on t.id = p.id where p.id = 1)`
- join in DELETE: `delete from posts where id = (select p.id from posts as p join tags as t on t.id = p.id where p.id = 1)`
- join in a subquery: `select id from users where id = (select p.user_id from posts as p join tags as t on t.id = p.id where p.id = 1)`
- subquery in FROM of a subquery: `select id from users where id in (select user_id from (select user_id from posts))`
- IN of a SELECT without FROM: `select id from users where id in (select 'u1')`
- IN of a SELECT without FROM and with WHERE, GROUP BY, HAVING, or LIMIT: `select id from users where id in (select 'u1' limit 1)`
- IN of VALUES: `select id from users where id in (values ('u1'))`
- IN of a table: `select id from users where id in tags`
- IN of a table-valued function: `select id from posts where id in generate_series(1, 2)`
- IN of a subquery as a value: `select id in (select post_id from tags) as v from posts`
- IN of a subquery in a subquery: `select id from users where id in (select user_id from posts where id in (select post_id from tags))`
- IN of a subquery in SET: `update posts set views = id in (select post_id from tags)`
- IN of a subquery in DO UPDATE: `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x' where id in (select id from posts)`
- IN of a subquery in VALUES: `insert into posts values (9, 'u1', 'x', 1 in (select id from posts), null, null)`
- IN of a subquery or a table in CASE or a function: `select iif(id in (select post_id from tags), 'x', 'y') as v from posts`
- subquery in an IN list: `select id from users where id in ((select user_id from posts where id = 1), 'u2')`
- column with the name of a table: `select main.posts.id from posts`
- correlated subquery in HAVING: `select user_id from posts group by user_id having user_id in (select u.id from users as u where u.id = posts.user_id)`
- correlated subquery in the select list beside an aggregate or a GROUP BY: `select user_id, (select max(u.age) from users as u where u.id = posts.user_id) as age from posts group by user_id`
- correlated subquery in the select list of a SELECT DISTINCT: `select distinct user_id, (select max(u.age) from users as u where u.id = posts.user_id) as age from posts`
- column outside GROUP BY in a correlated subquery: `select user_id, (select max(t.id) from tags as t where t.post_id = posts.id) as t from posts group by user_id`
- column beside an aggregate in a correlated subquery: `select count(*) as n, (select max(t.id) from tags as t where t.post_id = posts.id) as t from posts`
- correlated subquery in SET that reads the table of the update: `update posts set views = (select max(p.views) from posts as p where p.user_id = posts.user_id)`
- correlated subquery in SET that reads a table whose rows ON UPDATE CASCADE of the update changes: `update users set id = 'x', age = (select count(*) from likes where user_id = users.id)`
- aggregate of columns outside a subquery alone: `select (select max(users.id) from posts) as v from users`
- subquery in a subquery: `select id from users where id = (select user_id from posts where id = (select post_id from tags where id = 3))`
- subquery in CASE or a function: `insert into tags values (coalesce((select max(id) from posts), 0), 1, 'x')`
- subquery in an expression: `select (select max(id) from tags) + 1 as v from posts`
- subquery in ORDER BY: `select id from users order by (select max(id) from posts), id`
- subquery in ORDER BY of a SELECT DISTINCT: `select distinct name from users order by (select max(id) from posts)`
- subquery in HAVING: `select user_id from posts group by user_id having (select max(id) from tags) = 1`
- subquery in an expression in HAVING: `select user_id from posts group by user_id having coalesce((select max(id) from tags), 1) = 1`
- subquery in RETURNING: `update posts set views = 1 returning (select max(id) from tags) as v`
- subquery in DO UPDATE: `insert into tags values (1, 1, 'x') on conflict (id) do update set tag = (select max(tag) from tags)`
- subquery in an expression in DO UPDATE: `insert into tags values (1, 1, 'x') on conflict (id) do update set post_id = (select max(id) from posts) + 1`
- subquery in the ON of a LEFT JOIN in a form that does not run there: `select p.id from posts as p left join tags as t on t.id = p.id and t.tag like (select max(name) from users)`
- column outside a subquery in its GROUP BY: `select id from posts where 1 = (select count(*) from tags group by posts.id)`
- column outside a subquery in its ORDER BY: `select id, (select tag from tags order by posts.id, id limit 1) as v from posts`
- alias of the select list in a subquery: `select title as n from posts where exists (select id from tags where tag = n)`
- subquery of more than one column: `select id from posts where user_id = (select id, name from users where id = 'u1')`
- aggregate in a subquery: `select id from users where exists (select count(*) from posts)`
- GROUP BY clause: `select id from users where exists (select user_id from posts group by user_id)`
- join in … that names a table outside it
- join in … by a subquery that names a table outside it
- IN of a subquery
- subquery beside LIKE
- DISTINCT of a column outside a subquery
- subquery
- column outside a subquery that has the name of an alias in it
- column of a table outside a subquery that has the name of a table in it, beside a column in the subquery of the same name
- alias of an aggregate or a window function of the select list in a subquery
- subquery after a sign
- subquery of \* of more than one column beside a value
- second subquery of \* of more than one column
- competing subquery errors
- competing subquery errors in …
- competing errors in a subquery of IN
- date or time in the select list of a subquery

<!-- end -->

## Aggregates and GROUP BY

The aggregates are `count(*)`, `count(v)`, `count(DISTINCT v)`, `min`, `max`, `sum`, and `avg`, of columns and expressions, also inside expressions. As in SQLite, `sum` of no rows is `NULL`.

`GROUP BY` takes columns, expressions, aliases, and positions. Every column in the select list, `HAVING`, and `ORDER BY` must stand in `GROUP BY` or in an aggregate. `HAVING` takes aggregates, also ones that the select list lacks, and no aliases.

```sql
select count(*) as n, coalesce(sum(views), 0) as views, avg(rating order by id) as rating, max(views) - min(views) as spread from posts;
select user_id, count(*) as n, count(distinct views) as different from posts group by user_id having count(*) > 1 order by n desc, user_id;
select substr(created, 1, 7) as month, count(case when active = 1 then 1 end) as active from users group by month order by month;
select u.id, u.name, count(p.id) as posts from users as u left join posts as p on p.user_id = u.id group by u.id, u.name order by u.id, u.name;
```

### Refused

<!-- refused: Aggregates and GROUP BY -->

- column named twice in GROUP BY: `select user_id, count(*) from posts group by user_id, user_id`
- \* beside an aggregate: `select *, count(*) from users`
- \* with GROUP BY: `select *, count(*) from tags group by id`
- DISTINCT in a call: `select lower(distinct name) from users`
- DISTINCT in sum or avg: `select sum(distinct views) as n from posts`
- DISTINCT in total: `select total(distinct views) as n from posts`
- DISTINCT in group\_concat or string\_agg: `select group_concat(distinct tag) as v from tags`
- HAVING other than a condition: `select user_id from posts group by user_id having count(*)`
- HAVING clause: `select 1 having 1 = 1`
- aggregate other than count, min, max, sum, avg, or total: `select user_id, group_concat(title) from posts group by user_id`
- FILTER clause: `select count(*) filter (where active = 1) as n from users`
- column beside an aggregate: `select id, max(views) from posts`
- column outside GROUP BY: `select user_id, count(*) as n from posts group by user_id having n > 1`
- aggregate without FROM: `select count(*) as n`
- count without \*: `select count() as n from users`
- value in GROUP BY: `select count(*) as n from users group by 'x'`
- ORDER BY clause: `select max(views order by id) as n from posts`
- sum of a REAL without ORDER BY in the call: `select sum(rating) as n from posts`
- avg of a REAL without ORDER BY in the call: `select user_id, avg(rating) as n from posts group by user_id`
- total of a REAL without ORDER BY in the call: `select total(rating) as n from posts`
- sum of a REAL under an ORDER BY in the call that can tie: `select sum(rating order by views) as n from posts`
- avg of a REAL under an ORDER BY in the call that can tie: `select avg(rating order by views) as n from posts`
- total of a REAL under an ORDER BY in the call that can tie: `select total(rating order by views) as n from posts`
- constant in the ORDER BY of a call: `select sum(views order by 1) as n from posts`
- randomblob in the ORDER BY of a call: `select sum(views order by randomblob(8)) as n from posts`
- NULLS FIRST or NULLS LAST in the ORDER BY of a call: `select sum(views order by parent nulls last) as n from posts`
- literal before IS in HAVING: `select user_id from posts group by user_id having 1 is null`
- ALL in a call
- second aggregate in WHERE
- second aggregate in WHERE and ON
- duplicate aggregate with randomblob
- more than 999 terms in the ORDER BY of a call
- duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names
- min or max of two values that differ only in the join that they come from, with an expression in GROUP BY and a window function
- min or max of a column written with its table and of one without, in a subquery with GROUP BY
- min or max of a value with more than 1,000 parts beside another, with an expression in GROUP BY and a window function
- GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX

<!-- end -->

## ORDER BY and LIMIT

`ORDER BY` takes columns, aliases, and positions, and with `GROUP BY` also the grouped expressions and aggregates, each `ASC` or `DESC`. `NULL` sorts first ascending and last descending.

A query gives the same rows in the same order each time. So one that can return more than one row needs an `ORDER BY` in which no two rows can tie, and is refused without it. A query that returns one row at the most needs none, such as one with an aggregate and no `GROUP BY`, or with `=` on the whole primary key in `WHERE`. A subquery and a common table expression need an order only for a `LIMIT`, and an `ORDER BY` inside one does not order the query around it. The `ORDER BY` must name:

- every column of the primary key, or of one unique set of `NOT NULL` columns, of each table in `FROM`;
- with `GROUP BY`, every grouping term;
- with `DISTINCT`, every result column, or such keys if the list holds them;
- with `UNION` or `UNION ALL`, every result column;
- over a subquery or a common table expression, what these rules ask of its `SELECT`, or its `row_number()` with every term of the `PARTITION BY`.

`LIMIT` takes an integer or a parameter, and needs the same order.

Three things can stand in for a part of the order, or for all of it:

- **A pinned column** counts as named, in a unique set also where it takes `NULL`. `WHERE`, or the `ON` of an inner join, pins a column by `=` with a value that has no column of the query: a literal, a parameter, or a subquery. `IN`, `IS NULL`, and a condition under `OR` pin nothing, and neither does the inside of a subquery in `FROM`.
- **A column that follows from the named ones** counts as named: every column of a table whose key is named, and a column that `WHERE` or `ON` sets by `=` to one that is named. So `ORDER BY p.id` is enough for posts and their authors. A unique set that takes `NULL` counts where a condition leaves the `NULL`s out, such as `code IS NOT NULL` or `code > 3`.
- **A list in which tied rows cannot differ**, one that reads only columns that are named or count as named, and, in a subquery, columns of the query around it, needs no more. A `REAL` that is named or pinned does not count here, as `0.0` and `-0.0` tie.

A subquery used as a value has stricter rules for its `LIMIT`: nothing follows from the named columns, so a join needs a key of each table, and the last rule holds for tables alone.

`UNION ALL` can give both `0.0` and `-0.0`, which no `ORDER BY` tells apart, so a query that returns its rows with a `REAL` column among them is refused.

`ORDER BY random()` gives the rows in another random order each time, also under a `LIMIT`. It must be the only term, and of the query itself: not of a subquery, a `UNION`, or the `SELECT` of an `INSERT`.

In `EXISTS`, a `LIMIT` needs no order. An aggregate without `GROUP BY` gives one row and takes no `LIMIT`.

```sql
select id, name from users order by age desc, id;
select id, lower(name) as sort_name from users order by sort_name, id limit 10;
select id, name from users where id = 'u1' limit 1;
select views from posts where user_id = 'u1' order by views desc limit 1;
select id, code from codes order by code limit 2;
select p.id, u.name from posts as p join users as u on u.id = p.user_id order by p.views desc, p.id limit 10;
select id, name from users order by random() limit 3;
select user_id, count(*) as n from posts group by user_id order by count(*) desc, user_id limit 3;
-- with views = 10, id = 3, n = 2
select id, title, views from posts where views <= :views and (views < :views or id > :id) order by views desc, id limit :n;
```

### Refused

<!-- refused: ORDER BY and LIMIT -->

- column named twice in ORDER BY: `select id from users order by name, id, name`
- ORDER BY other than a GROUP BY column: `select user_id, count(*) as n from posts group by user_id order by n + 1, user_id`
- ORDER BY with an aggregate: `select count(*) as n from users order by id`
- ORDER BY an aggregate in a scalar subquery without grouped LIMIT: `select id from users where id = (select user_id from posts group by user_id order by count(*) desc)`
- ORDER BY an aggregate in a subquery of IN without LIMIT: `select id from users where id in (select user_id from posts group by user_id order by count(*))`
- parentheses in ORDER BY: `select id from users order by (name), id`
- parentheses in GROUP BY: `select count(*) as n from posts group by (views)`
- position in ORDER BY other than a decimal number: `select id from posts order by +1`
- expression in ORDER BY: `select id from users order by lower(name), id`
- ORDER BY without FROM: `select 1 as n order by n`
- ORDER BY without LIMIT in a CTE or a subquery in FROM: `select id from (select id from posts order by views, id)`
- ORDER BY outside the list of SELECT DISTINCT: `select distinct name from users order by created`
- NULLS FIRST or NULLS LAST: `select id from users order by age asc nulls last, id`
- OFFSET: `select id from users order by id limit 2 offset 1`
- SELECT of more than one row without ORDER BY: `select id from users`
- SELECT with an ORDER BY that can tie: `select id, views from posts order by views desc`
- LIMIT with an aggregate: `select count(*) as n from users limit 1`
- LIMIT without FROM: `select 1 as n limit 1`
- LIMIT without ORDER BY on every GROUP BY column: `select user_id, count(*) as n from posts group by user_id order by n desc limit 1`
- LIMIT without ORDER BY: `select id from users limit 2`
- LIMIT under an ORDER BY that can tie: `select id from posts order by views desc limit 2`
- LIMIT on a join without ORDER BY on all primary keys: `select p.id, q.title from posts as p join posts as q on q.user_id = p.user_id order by p.id limit 2`
- GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain: `select min(v) from (select parent, max(rating) as v from (select * from posts order by id desc limit 9) group by parent, id) where parent = 1`
- LIMIT on SELECT DISTINCT without ORDER BY: `select distinct name from users limit 1`
- LIMIT on SELECT DISTINCT under an ORDER BY that can tie: `select distinct name, age from users order by name limit 1`
- LIMIT on a compound SELECT without ORDER BY: `select id from users union all select user_id from posts limit 1`
- LIMIT on a compound SELECT whose rows can tie in the ORDER BY: `select id, name from users union all select user_id, title from posts order by 1 limit 1`
- LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY: `select id, name from (select id, name from users) order by name limit 1`
- LIMIT of an expression: `select id from users order by id limit 1 + 1`
- LIMIT other than an integer: `select id from users order by id limit '2'`
- negative LIMIT: `select id from users order by id limit -1`
- ORDER BY an aggregate with DISTINCT
- position in GROUP BY other than a decimal number
- value in ORDER BY
- ORDER BY an expression after \* in the list of SELECT DISTINCT
- ordering term
- LIMIT on a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY
- … over a join of a UNION ALL whose order shows
- LIMIT clause

<!-- end -->

## WITH and compound selects

`WITH` stands before a `SELECT` that is a statement or whose rows an `INSERT` takes, and not in a subquery. A common table expression is read where a table is: alone in `FROM`, in a join, in an arm of a `UNION`, and by another common table expression, but not in the subquery of a condition or a result column. Several places can read the same one. It cannot read itself. Its `SELECT`, like that of a subquery in `FROM`, takes an `ORDER BY` only with a `LIMIT`.

`UNION ALL` and `UNION` join `SELECT`s with as many columns each, and can be mixed. A compound runs as a statement, in a common table expression, in a subquery in `FROM`, and in an `INSERT`. `ORDER BY` and `LIMIT` after the last `SELECT` hold for all, and name result columns by name or position. `UNION` and `ORDER BY` need one type for each column in all the `SELECT`s.

```sql
with totals as (select user_id, sum(views) as views from posts group by user_id) select user_id, views from totals where views > 5 order by views desc, user_id limit 10;
with totals as (select user_id, sum(views) as views from posts group by user_id) select u.name, t.views from users as u join totals as t on t.user_id = u.id order by u.id;
with popular as (select id, user_id from posts where views > 5), authors (id) as (select distinct user_id from popular) select id from authors order by id;
select 'post' as kind, id, title as name from posts union all select 'tag', id, tag from tags order by kind, id, name limit 5;
select user_id from posts union select id from users order by 1;
select id from (select id from posts order by views desc, id limit 1) as top union all select id from tags order by id;
```

### Refused

<!-- refused: WITH and compound selects -->

- WITH RECURSIVE: `with recursive x as (select id from users) select id from x`
- CTE that reads itself: `with c (id) as (select id from posts where id = 1 union all select p.id from posts as p join c on p.parent = c.id) select id from c`
- CTE in a subquery: `with x as (select user_id from posts) select id from users where id in (select user_id from x)`
- part of a CTE that nothing reads: `with x as (select id from posts order by id) select id from users where id = 'u1'`
- MATERIALIZED: `with x as materialized (select id from users) select id from x`
- VALUES as a statement: `values (1), (2)`
- VALUES in a compound SELECT: `select id from posts union all values (1)`
- VALUES in a CTE or a subquery in FROM: `with x as (values (1)) select * from x`
- EXCEPT: `select id from users except select user_id from posts`
- INTERSECT: `select id from users intersect select user_id from posts`
- compound SELECT as a value: `select id from users where id = (select max(id) from users union all select 'x')`
- compound SELECT in EXISTS: `select id from users where exists (select id from posts union all select id from tags)`
- compound SELECT in a subquery of IN: `select id from posts where id in (select id from posts union all select id from tags)`
- ORDER BY or LIMIT before the last SELECT of a compound
- name of a column in the ORDER BY of a compound that reads sqlite\_master
- common table expression
- VALUES
- UNION
- UNION ALL
- compound SELECT
- more than five columns of one name in a CTE or a subquery in FROM

<!-- end -->

## Window functions

There are two window functions, each a whole result column. `count(*) OVER ()` gives the number of rows before the `LIMIT`, and with `GROUP BY` the number of groups. `row_number() OVER (PARTITION BY ... ORDER BY ...)` numbers the rows from 1 in each partition, or all of them without `PARTITION BY`. The terms of `PARTITION BY` and `ORDER BY` together must include the primary key, or one unique set of `NOT NULL` columns, of each table, where a [pinned column](#order-by-and-limit) counts as named. Two rows of a `UNION ALL` can differ in the sign of a zero alone, which no order tells apart, so a `row_number()` over one is refused beside a `real` column that can be `-0.0`; `x + 0.0` is never `-0.0`. The `ORDER BY` of the statement can name the number by its alias, and a `SELECT` around the statement can filter by it.

```sql
select id, title, count(*) over () as total from posts where user_id = 'u1' order by id limit 1;
select user_id, count(*) over () as authors from posts group by user_id order by user_id;
select id, row_number() over (order by views desc, id) as place from posts order by place;
with ranked as (select id, user_id, title, row_number() over (partition by user_id order by views desc, id) as n from posts) select id, user_id, title from ranked where n = 1 order by id;
```

### Refused

<!-- refused: Window functions -->

- FILTER beside OVER: `select count(*) filter (where views > 1) over () as n from posts`
- row\_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window: `select row_number() over (order by views) as n from (select id, views from posts)`
- row\_number under an ORDER BY that can tie: `select id, row_number() over (order by views) as n from posts`
- row\_number without ORDER BY in its window: `select row_number() over () as n from posts`
- row\_number with GROUP BY: `select user_id, row_number() over (order by user_id) as n from posts group by user_id`
- row\_number without OVER: `select row_number() as n from posts`
- window function other than row\_number and count(\*) over (): `select id, rank() over (order by views) as n from posts`
- window function outside the select list: `select id from posts where row_number() over (order by id) = 1`
- window function in ORDER BY: `select id from posts order by row_number() over (order by id)`
- window function in RETURNING: `update posts set views = 1 returning count(*) over () as n`
- window function in an expression: `select row_number() over (order by id) + 1 as n from posts`
- window function in a subquery: `select id from posts where 1 = (select count(*) over () from tags where id = 1)`
- window function in the list of EXISTS: `select id from posts where exists (select count(*) over () from tags)`
- window function without FROM: `select count(*) over () as n`
- window function beside an aggregate without GROUP BY: `select max(id) as m, count(*) over () as n from posts`
- window frame of row\_number: `select row_number() over (order by id rows unbounded preceding) as n from posts`
- WINDOW clause: `select id from posts window w as (order by id)`
- named window: `select id, row_number() over w as n from posts window w as (order by id)`
- \* in row\_number: `select row_number(*) over (order by id) as n from posts`
- OVER after a function that is no window function: `select lower(title) over () as v from posts`
- constant in a window: `select row_number() over (partition by 1 order by id) as n from posts`
- constant as the ORDER BY of a window: `select row_number() over (order by 1) as n from posts`
- expression with a window function in ORDER BY: `select id from posts order by row_number() over (order by id) + 1`
- expression with the alias of a window function in ORDER BY: `select id, row_number() over (order by id) as n from posts order by n + 1`
- FILTER beside a PARTITION BY
- NULLS FIRST or NULLS LAST in a window
- row\_number over a join of a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window
- count(\*) over () in ORDER BY
- window function in the ORDER BY of SELECT DISTINCT
- window function in GROUP BY
- window function in a subquery of IN
- window function and a column beside an aggregate without GROUP BY
- window function over an aggregate without GROUP BY
- OVER clause
- aggregate in a window
- aggregate over a window
- aggregate over a window with GROUP BY
- window definition
- window frame
- window
- frame bound

<!-- end -->

## Expressions and functions

Expressions run in the select list, in conditions, in `GROUP BY`, in `VALUES`, `SET`, and `RETURNING`, and, without columns, parameters, and JSON, in a `DEFAULT`.

- **Operators:** `+`, `-`, `*`, `/`, a unary `-`, and `||`. Integers divide to an integer. An overflow and a division by zero are errors, which match `s4ql.ErrEvaluation`.
- **Choice:** `CASE`, `coalesce`, `ifnull`, `nullif`, and `iif`, also spelled `if`.
- **Text:** `lower`, `upper`, `length`, `octet_length`, `substr`, also spelled `substring`, `replace`, `trim`, `ltrim`, `rtrim`, `instr`, `unicode`, `char`, and `hex`.
- **Numbers and types:** `abs`, `round`, `min` and `max` of several values, `typeof`, and `CAST` to `INT`, `INTEGER`, `REAL`, `TEXT`, or `BLOB`.
- **The current time,** in UTC and the same throughout a statement: `CURRENT_TIMESTAMP`, `CURRENT_DATE`, `CURRENT_TIME`, `datetime()`, `date()`, `time()`, `unixepoch()`, `julianday()`, and `strftime(format)`. The functions also take `'now'`, and no other time.
- **Random bytes:** `randomblob(n)`, new at each call.
- **JSON in a text:** `doc -> '$.path'` gives the JSON text of a value. `CAST(doc ->> '$.path' AS TEXT)`, `AS INTEGER`, or `AS REAL` gives the value itself, and `doc ->> '$.path' IS NULL` tells whether it is missing or a JSON `null`.
  - The path is a string in the statement and starts with `$`, as in `$.a.b`, `$."a b"`, `$.a[0]`, and `$.a[#-1]` for the last element.
  - `->` compares by `=`, `<>`, `IN`, and `NOT IN` with JSON texts in the statement, such as `'[]'` or `'"login"'`.
  - A document that is not strict JSON is an error, and so is a value of another type than the `CAST`; a boolean casts to the integer 1 or 0. A missing value and a JSON `null` in a `CAST` are `NULL`.

```sql
select views * 2 - 1 as a, views / 3 as whole, views / 3.0 as exact, -(views + 1) as b from posts order by id;
select upper(substr(title, 1, 1)) || substr(title, 2) as title, replace(title, 'o', '0') as zeros, length(trim(title)) as size, instr(title, 'e') as place from posts order by id;
select coalesce(rating, 0.0) as rating, nullif(views, 0) as views, iif(views > 5, 'hot', 'new') as state, case user_id when 'u1' then 'Ann' else 'other' end as author from posts order by id;
select abs(-3) as a, round(2.567, 2) as b, min(3, 1) as c, max('a', 'b') as d, typeof(1.5) as e, hex(x'ff') as f;
select id from users where substr(created, 1, 7) = strftime('%Y-%m', 'now') order by id;
select cast(doc ->> '$.kind' as text) as kind, sum(cast(doc ->> '$.n' as integer)) as n from events where doc ->> '$.kind' is not null group by cast(doc ->> '$.kind' as text) order by kind;
select id, doc -> '$.tags' as tags, cast(doc ->> '$.tags[0]' as text) as first from events where cast(doc ->> '$.ok' as integer) = 1 order by id;
select id from events where doc -> '$.tags' <> '[]' order by id;
```

### Refused

<!-- refused: Expressions and functions -->

- \* as an argument: `select hex(*) from users`
- randomblob in GROUP BY: `select count(*) as n from posts group by hex(randomblob(2))`
- randomblob in a window: `select row_number() over (order by hex(randomblob(2)), id) as n from posts`
- randomblob in a compound SELECT: `select hex(randomblob(2)) as v from posts union all select id from users`
- randomblob in a CTE or a subquery in FROM: `select v from (select hex(randomblob(2)) as v from posts)`
- binary operator: `select id from posts where id % 2 = 0`
- ~ operator: `select ~views as v from posts`
- + sign: `select id from posts where +views = 10`
- second sign: `select id from posts where views = - -10`
- string after a sign: `select id from posts where views = -'10'`
- blob after a sign: `select -x'01' as v`
- NULL after a sign: `select -null as v`
- parentheses: `select id from users where (id) = 'u1'`
- function that s4ql does not have: `select soundex(title) from posts`
- random other than randomblob: `select id from users where random() > 0`
- strftime without a format: `select strftime()`
- modifier of a date and time function: `select datetime('now', '-1 day')`
- time value other than 'now': `select date('2026-01-01')`
- wrong number of arguments: `select lower(name, 'x') from users`
- type of CAST other than INTEGER, REAL, TEXT, and BLOB: `select cast(views as varchar) as v from posts`
- length of randomblob below 1: `select hex(randomblob(0))`
- ->> without a CAST directly around it: `select doc ->> '$.kind' as kind from events`
- type of CAST around ->> other than TEXT, INTEGER, and REAL: `select cast(doc ->> '$.n' as numeric) as n from events`
- CAST of ->> to BLOB: `select cast(doc ->> '$.kind' as blob) as v from events`
- CAST of ->> tested for NULL: `select id from events where cast(doc ->> '$.kind' as text) is null`
- CAST of -> to TEXT: `select cast(doc -> '$.tags' as text) as tags from events`
- CAST of -> to a number: `select cast(doc -> '$.n' as integer) as n from events`
- -> as a number: `select doc -> '$.n' + 1 as n from events`
- -> compared by its order: `select id from events where doc -> '$.kind' > '"login"' and id < 3`
- -> compared with another value than a text of JSON in the statement: `select id from events where doc -> '$.n' = 3`
- -> or ->> after another: `select doc -> '$.user' -> '$.name' as name from events`
- concatenation before -> or ->>: `select 'kind ' || doc -> '$.kind' as v from events`
- ->> as a condition: `select id from events where doc ->> '$.ok'`
- -> as a condition: `select id from events where doc -> '$.n'`
- JSON path that is an integer: `select doc -> 0 as v from events`
- JSON path that is no string in the statement: `select doc -> ? as v from events`
- JSON …: `select doc -> 'kind' as kind from events`
- json: `select json(doc) as doc from events`
- jsonb: `select jsonb(doc) as doc from events`
- json\_extract: `select json_extract(doc, '$.kind') as kind from events`
- json\_type: `select id from events where json_type(doc, '$.kind') = 'null'`
- json\_array\_length: `select id from events where json_array_length(doc, '$.tags') = 0 and id = 2`
- json\_valid or json\_error\_position: `select id from events where json_valid(doc) = 0`
- json\_array, json\_object, json\_quote, or json\_pretty: `select json_object('id', id) as v from events`
- json\_set, json\_insert, json\_replace, json\_remove, json\_patch, or json\_array\_insert: `update events set doc = json_set(doc, '$.n', 4) where id = 1`
- json\_group\_array or json\_group\_object: `select json_group_array(id) as ids from events`
- … as the length of randomblob: `select hex(randomblob('16')) = ''`
- division by zero: `select 1 / 0 as v`
- RAISE: `select raise(abort, 'x')`
- parameter after a sign
- timediff
- char without an argument

<!-- end -->

## Names, literals, and parameters

A name stands bare or in double quotes, and a text in single quotes, with `''` for a quote in it. A name that is a keyword, such as `order`, needs the double quotes. Literals are decimal integers, reals such as `1.5` and `1e3`, texts, blobs such as `x'6162'`, and `NULL`. Comments are free.

A parameter is `?`, `?1`, `:name`, `@name`, or `$name`, and a statement has parameters of one kind. A number or a name can stand in several places, which all have the value of one argument.

By position, the arguments go to `?` in the order of the text, to `?1` and `?2` by number, and to names in the order in which the text first has them. By name, `sql.Named("id", 1)` goes to `:id`, `@id`, or `$id`; the case of the name counts. A statement takes its arguments all by position or all by name, one for each parameter, no fewer and no more.

```sql
/* a comment */ select id as "user id" from "users" where name = 'O''Hara';
select -5 as i, 1.5 as r, 1e3 as e, x'6162' as b, null as n;
-- with 'u1', 'u2', 1
select id from users where id in (?, ?) and active = ? order by id;
-- with 'ann'
select id from users where lower(name) = ?1 or email = ?1 order by id;
-- with id = 'u1', age = 36
update users set age = $age where id = $id;
```

### Refused

<!-- refused: Names, literals, and parameters -->

- parameters of two kinds, … and …: `select id from users where id = ? and name = :name`
- parameter …, which is number … for SQLite: `select id from posts where id = :2`
- parameter with another name than ASCII letters, digits, and \_: `select id from users where id = $a::b`
- parameter that starts with #: `select id from users where id = #id`
- parameter with a number that starts with 0: `select id from users where id = ?01`
- parameter with a number outside 1 to 32766: `select id from users where id = ?0`
- name in backticks: `` select `id` from users ``
- name in brackets: `select [id] from users`
- single-quoted name: `select id as 'key' from users`
- empty name: `create table "" (id int primary key) strict, without rowid`
- hex literal: `select id from posts where views = 0x0A`
- number with a digit separator: `select id from posts where views < 1_000`
- integer outside 64 bits: `select id from posts where views < 9223372036854775808`
- infinite real number: `select id from posts where rating < 1e999`
- unclosed comment at the end of CREATE INDEX: `create index i on users (name) /*;`
- number
- the argument named … of type …
- comment at the end of ALTER TABLE ADD COLUMN
- NUL byte
- invalid UTF-8
- space after a statement that SQLite reads as part of a token
- space at the end of the text that SQLite reads as part of a token

<!-- end -->

## Types

A value must have the type of its column, when it is stored and when it is compared: `3.0` and not `3` for a `REAL`. Arithmetic mixes integers and reals; a comparison, `IN`, and `UNION` do not. `||` takes texts, and so do the text functions, some of them blobs too; `CAST(v AS TEXT)` makes a text of a number. A `NULL` can be stored in any column that is neither `NOT NULL` nor in the primary key, and equals nothing. The literal `NULL` is refused in arithmetic, in `||`, and as the argument of a text function.

An argument has the type of its Go value: an integer for `INT` and `INTEGER`, a `float64` for `REAL`, a `string` for `TEXT`, a `[]byte` that is not nil for `BLOB`, and nil for `NULL`. A `bool` and a `time.Time` are refused. Only the run finds a wrong type, since the text of a statement does not tell the types of its columns.

```sql
select id from posts where rating >= 4.0 order by id;
update posts set rating = 5.0 where id = 1;
-- with 5
update posts set rating = cast(? as real) where id = 2;
select id from posts where rating > cast(views as real) order by id;
select title || ': ' || cast(views as text) as label, views + 0.5 as mixed from posts order by id;
```

### Refused

<!-- refused: Types -->

- result column … of the SELECT, of …, for the column … of type …: `insert into events (id, doc) select id, coalesce(null, views, title) from posts`
- values of several types in …: `select max(iif(views > 5, 1, 'x')) as v from posts`
- … in arithmetic: `select id from posts where views + '1' = 11`
- … in a concatenation: `select title || views as v from posts`
- REAL column as a value of CASE or of a function in RETURNING: `update posts set views = 1 returning coalesce(rating, 1.5) as v`
- … compared with …: `select id from posts where rating > 3`
- … in a call of …: `select lower(views) as v from posts`
- … for the column … of type …: `update posts set rating = 5 where id = 1`
- … in sum: `select sum(title) from posts`
- … in avg: `select avg(title) from posts`
- … in total: `select total(title) from posts`
- … as an argument: `select lower(5) as v`
- values of several types beside …
- integers and reals in …
- text and a blob in a call of instr
- argument …, for LIMIT, which takes an integer from 0
- argument …, which is text that …
- argument …, which is a real that is not a number
- argument …, which is an infinite real
- argument …, which has no value
- argument …, which is …
- argument …, which is …, for …
- argument … of type …
- the column … of type … …
- an alias …
- … in a comparison
- … as a condition

<!-- end -->

## Limits

SQLite's limits hold: 32,766 parameters in a statement, 2,000 columns in a table or a result, 500 `SELECT`s in a compound, 1,000 levels in an expression, where each `AND` and `OR` of a chain is one, and 1,000,000,000 bytes in a text or a blob. s4ql adds its own: eight tables in a join, 250 columns in an index or a key, and 100 open parentheses. A statement that sorts, groups, or holds more than `Options.SpoolLimit`, 1 GiB by default, fails with `s4ql.ErrSpoolLimit`.

### Refused

<!-- refused: Limits -->

- the name … of the …, with which a statement in the cache or one of SQLite's may be longer than the length limit
- the rename of the table …, for whose name a statement of SQLite's may be longer than the length limit
- SELECT DISTINCT of more than 999 columns
- WHERE deeper than SQLite's limit
- compound SELECT of more than 500 SELECTs
- more than 1000 SELECTs, each CTE counted once for every SELECT that reads it
- more than 100 CTEs and subqueries in FROM, each read by the next
- UNION of more than 999 columns
- window function over a row over the length limit
- parentheses deeper than 100
- parameter beyond SQLite's limit
- the …, whose statement in the cache is longer than the length limit
- the column … of the table …, for which the cache or SQLite writes a statement that may be longer than the length limit
- more than 250 columns in a …
- statement beyond a limit of the parser
- expression deeper than SQLite's limit
- more than 1000 aggregates
- more than 999 grouping keys
- more than 999 join sort keys
- more than 999 sort keys including group tie-breakers
- more than 999 sort keys over a CTE or a subquery in FROM
- index beyond SQLite's limit
- index of more than 250 columns
- count(DISTINCT) of a value over the length limit
- grouping record over the length limit within SQLite lookaside

<!-- end -->
