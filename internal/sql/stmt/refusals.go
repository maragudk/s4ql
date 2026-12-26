package stmt

import (
	"fmt"
	"strings"
)

// Refusal is an entry of [Refusals]: a form that s4ql does not support, and what to write instead of it.
type Refusal struct {
	// Name of the form, as [NotSupportedError.What] has it before the first "; ", with … for a part that comes
	// from the statement or its tables. A name matches the first entry that has it.
	Name string

	// Clause of a statement that the form belongs to, one of [Clauses].
	Clause string

	// Advice says what to write instead, or that no rewrite as one statement is known and what to do then. It is
	// "" where every message of the name goes on with advice of its own, which depends on the statement.
	Advice string

	// Example is a statement that is refused with the name, over tables of users, posts, tags, and events, or "" where
	// none is short enough to read.
	Example string

	// Write holds what the advice for the example leads to: one statement that gives the same rows, or several
	// whose rows an application puts together. It is empty where the advice names no statement, or where the
	// message of the example holds the statement itself.
	Write []string
}

// The clauses of [Refusal.Clause].
const (
	ClauseStatements  = "Statements"
	ClauseTables      = "Tables and indexes"
	ClauseWrites      = "INSERT, UPDATE, and DELETE"
	ClauseSelect      = "The select list"
	ClauseFrom        = "FROM and joins"
	ClauseWhere       = "Conditions"
	ClauseSubqueries  = "Subqueries"
	ClauseGroup       = "Aggregates and GROUP BY"
	ClauseOrder       = "ORDER BY and LIMIT"
	ClauseWith        = "WITH and compound selects"
	ClauseWindows     = "Window functions"
	ClauseExpressions = "Expressions and functions"
	ClauseParameters  = "Names, literals, and parameters"
	ClauseTypes       = "Types"
	ClauseLimits      = "Limits"
)

// Clauses in the order in which a reader meets them.
var Clauses = []string{ClauseStatements, ClauseTables, ClauseWrites, ClauseSelect, ClauseFrom, ClauseWhere, ClauseSubqueries, ClauseGroup,
	ClauseOrder, ClauseWith, ClauseWindows, ClauseExpressions, ClauseParameters, ClauseTypes, ClauseLimits}

// Advice that several forms have.
const (
	inTransaction  = "in one transaction"
	noneKnown      = "no rewrite as one statement is known to give these rows; "
	runFirst       = "run the subquery in a statement of its own first, in the same transaction, and pass its value as a ?"
	useTransaction = "use a transaction of the driver: BeginTx, Commit, and Rollback of database/sql"
	rebuild        = "create a table as it is to be, read the rows of the old one, insert them, and drop it, in one transaction"
	storedType     = "give a value of the column's type: 3.0 for 3 for a REAL, a number without quotes for an INT, a text in quotes for a TEXT, an argument of that type, or a CAST to it for an expression"
	mistake        = "correct the statement; SQLite gives an error for it too, or a value that no application wants"
	shorter        = "make it smaller, or run it as several statements in one transaction"
)

// Refusals holds each form that s4ql refuses, with what to write instead. A form without
// Advice has it in each of its messages.
var Refusals = []Refusal{
	// Statements.
	{Name: "BEGIN", Clause: ClauseStatements, Advice: useTransaction, Example: "begin immediate"},
	{Name: "COMMIT", Clause: ClauseStatements, Advice: useTransaction, Example: "commit"},
	{Name: "ROLLBACK", Clause: ClauseStatements, Advice: useTransaction, Example: "rollback"},
	{Name: "SAVEPOINT", Clause: ClauseStatements, Advice: "do the part that can fail in a transaction of its own, or check it with a SELECT before the write", Example: "savepoint s"},
	{Name: "RELEASE", Clause: ClauseStatements, Advice: "leave it out; s4ql has no savepoints", Example: "release s"},
	{Name: "second statement", Clause: ClauseStatements, Advice: "run each statement in a call of its own; a call of Exec without arguments takes several statements", Example: "select 1; select 2", Write: []string{"select 1", "select 2"}},
	{Name: "statement", Clause: ClauseStatements, Advice: "write a CREATE TABLE, CREATE INDEX, ALTER TABLE ADD COLUMN, DROP, SELECT, INSERT, UPDATE, or DELETE"},
	{Name: "a text that holds no statement", Clause: ClauseStatements, Advice: "leave the call out"},
	{Name: "EXPLAIN", Clause: ClauseStatements, Advice: "leave it out; the event of a statement in the log says which index it read", Example: "explain select id from users"},
	{Name: "EXPLAIN QUERY PLAN", Clause: ClauseStatements, Advice: "leave it out; the event of a statement in the log says which index it read", Example: "explain query plan select id from users"},
	{Name: "PRAGMA", Clause: ClauseStatements, Advice: "leave it out; s4ql has no settings in SQL, and the options of Open are its settings", Example: "pragma journal_mode = wal"},
	{Name: "PRAGMA value", Clause: ClauseStatements, Advice: "leave it out; s4ql has no settings in SQL, and the options of Open are its settings"},
	{Name: "VACUUM", Clause: ClauseStatements, Advice: "leave it out; there is no file to make smaller", Example: "vacuum"},
	{Name: "ANALYZE", Clause: ClauseStatements, Advice: "leave it out; s4ql plans without statistics", Example: "analyze"},
	{Name: "REINDEX", Clause: ClauseStatements, Advice: "leave it out, or drop the index and create it again", Example: "reindex"},
	{Name: "ATTACH", Clause: ClauseStatements, Advice: "open the other database with a DB of its own, and join its rows in the application", Example: "attach ':memory:' as x"},
	{Name: "DETACH", Clause: ClauseStatements, Advice: "leave it out; s4ql attaches no database", Example: "detach x"},
	{Name: "a statement that reads on a connection whose rows of an earlier query are open", Clause: ClauseStatements, Advice: "close the rows first, or read them all before the next statement"},
	{Name: "a statement while the rows of a query of a transaction on its connection are open", Clause: ClauseStatements},
	{Name: "a transaction that begins on a connection whose rows of an earlier query are open", Clause: ClauseStatements},
	{Name: "LastInsertId, since no table has a rowid", Clause: ClauseStatements},
	{Name: "the isolation level …", Clause: ClauseStatements, Advice: "leave the level out of the options of BeginTx; every transaction is serializable"},
	{Name: "a commit while the rows of a query of the transaction are read, so the transaction is rolled back and not committed", Clause: ClauseStatements, Advice: "close the rows before Commit"},

	// Tables and indexes.
	{Name: "table without STRICT and WITHOUT ROWID", Clause: ClauseTables, Advice: "add STRICT, WITHOUT ROWID after the parentheses, with a PRIMARY KEY and a type of STRICT for each column", Example: "create table notes (id text primary key, body text)", Write: []string{"create table notes (id text primary key, body text) strict, without rowid"}},
	{Name: "table without STRICT", Clause: ClauseTables, Advice: "add STRICT, as in STRICT, WITHOUT ROWID after the parentheses", Example: "create table notes (id text primary key, body text) without rowid", Write: []string{"create table notes (id text primary key, body text) strict, without rowid"}},
	{Name: "table without WITHOUT ROWID", Clause: ClauseTables, Advice: "add WITHOUT ROWID, as in STRICT, WITHOUT ROWID after the parentheses", Example: "create table notes (id text primary key, body text) strict", Write: []string{"create table notes (id text primary key, body text) strict, without rowid"}},
	{Name: "table without PRIMARY KEY", Clause: ClauseTables, Advice: "give it a PRIMARY KEY, such as id TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(16))))", Example: "create table notes (body text) strict", Write: []string{"create table notes (id text primary key default (lower(hex(randomblob(16)))), body text) strict, without rowid"}},
	{Name: "AUTOINCREMENT", Clause: ClauseTables, Advice: "leave it out, as nothing numbers the rows of a table without rowids; give the key in each INSERT, or make it id TEXT PRIMARY KEY DEFAULT (lower(hex(randomblob(16)))) and read it with RETURNING", Example: "create table notes (id integer primary key autoincrement, body text) strict", Write: []string{"create table notes (id text primary key default (lower(hex(randomblob(16)))), body text) strict, without rowid"}},
	{Name: "column type other than INT, INTEGER, REAL, TEXT, or BLOB", Clause: ClauseTables, Advice: "write INT for a boolean and an integer of any size, TEXT for VARCHAR, a date, and a time, REAL for a FLOAT, and one of these for ANY", Example: "create table notes (id int primary key, title varchar(255), done boolean) strict, without rowid", Write: []string{"create table notes (id int primary key, title text, done int) strict, without rowid"}},
	{Name: "column without a type", Clause: ClauseTables, Advice: "give it one of INT, INTEGER, REAL, TEXT, and BLOB", Example: "create table notes (id primary key) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "CHECK", Clause: ClauseTables, Advice: "leave it out, and check the value in the application before the write", Example: "create table notes (id int primary key, n int check (n > 0)) strict, without rowid", Write: []string{"create table notes (id int primary key, n int) strict, without rowid"}},
	{Name: "table constraint", Clause: ClauseTables, Advice: "leave a CHECK out, and check the values in the application before the write; leave a name without a constraint out", Example: "create table notes (id int primary key, n int, check (n > 0)) strict, without rowid", Write: []string{"create table notes (id int primary key, n int) strict, without rowid"}},
	{Name: "REFERENCES", Clause: ClauseTables, Advice: "write REFERENCES p (id), and after it nothing, ON DELETE CASCADE, ON DELETE SET NULL, or ON DELETE NO ACTION"},
	{Name: "foreign key action", Clause: ClauseTables, Advice: "write nothing, ON DELETE CASCADE, ON DELETE SET NULL, or ON DELETE NO ACTION after the REFERENCES"},
	{Name: "DEFERRABLE", Clause: ClauseTables, Advice: "leave it out"},
	{Name: "REFERENCES without the columns of the parent", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "MATCH", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) match full) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "ON DELETE RESTRICT", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) on delete restrict) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id) on delete no action) strict, without rowid"}},
	{Name: "ON DELETE SET DEFAULT", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) on delete set default) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column", Clause: ClauseTables},
	{Name: "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY", Clause: ClauseTables, Example: "create table notes (id int primary key, u text not null references users (id) on delete set null) strict, without rowid", Write: []string{"create table notes (id int primary key, u text not null references users (id)) strict, without rowid"}},
	{Name: "second ON DELETE of a FOREIGN KEY", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) on delete set null on delete cascade) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id) on delete cascade) strict, without rowid"}},
	{Name: "ON UPDATE …", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) on update cascade) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "ON INSERT of a FOREIGN KEY", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) on insert cascade) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "DEFERRABLE INITIALLY DEFERRED", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) deferrable initially deferred) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "DEFERRABLE without INITIALLY DEFERRED", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) deferrable) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "NOT DEFERRABLE", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (id) not deferrable) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "CONSTRAINT name of a FOREIGN KEY", Clause: ClauseTables, Example: "create table notes (id int primary key, u text constraint fk references users (id)) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "column named twice in a FOREIGN KEY", Clause: ClauseTables},
	{Name: "FOREIGN KEY to the table …, which does not exist", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references people (id)) strict, without rowid", Write: []string{"create table people (id text primary key) strict, without rowid", "create table notes (id int primary key, u text references people (id)) strict, without rowid"}},
	{Name: "FOREIGN KEY to the column …, which the table … does not have", Clause: ClauseTables, Example: "create table notes (id int primary key, u text references users (key)) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "FOREIGN KEY from the column … of the type … to … of the type …", Clause: ClauseTables, Example: "create table notes (id int primary key, u int references users (id)) strict, without rowid", Write: []string{"create table notes (id int primary key, u text references users (id)) strict, without rowid"}},
	{Name: "FOREIGN KEY to columns of the table … that are not unique together", Clause: ClauseTables, Example: "create table notes (id int primary key, n int references posts (views)) strict, without rowid", Write: []string{"create table notes (id int primary key, p int references posts (id)) strict, without rowid"}},
	{Name: "FOREIGN KEY to the column …, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL", Clause: ClauseTables},
	{Name: "COLLATE", Clause: ClauseWhere, Advice: "write lower(v) for v COLLATE NOCASE and rtrim(v) for v COLLATE RTRIM, on both sides of a comparison, leave COLLATE BINARY out, and in a table leave COLLATE out and write lower(c) in the queries", Example: "select id from users where name = 'ann' collate nocase"},
	{Name: "CONSTRAINT name", Clause: ClauseTables, Advice: "leave the name out", Example: "create table notes (id int constraint pk primary key) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "NULL constraint", Clause: ClauseTables, Advice: "leave it out; a column without NOT NULL takes NULL", Example: "create table notes (id int primary key, s text null) strict, without rowid", Write: []string{"create table notes (id int primary key, s text) strict, without rowid"}},
	{Name: "NULL or NOT NULL constraint", Clause: ClauseTables, Advice: "write NOT NULL once, or leave it out", Example: "create table notes (id int primary key, b int not null not null) strict, without rowid", Write: []string{"create table notes (id int primary key, b int not null) strict, without rowid"}},
	{Name: "ASC or DESC", Clause: ClauseTables, Advice: "leave it out of a PRIMARY KEY; an index can have it", Example: "create table notes (id int primary key desc) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "generated column", Clause: ClauseTables, Advice: "make it a column that each write sets, or compute it in each SELECT", Example: "create table notes (id int primary key, b int as (id + 1)) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "CREATE TABLE AS", Clause: ClauseTables, Advice: "create the table with its columns, read the rows, and insert them, in one transaction", Example: "create table notes as select id from users", Write: []string{"create table notes (id text primary key) strict, without rowid", "select id from users"}},
	{Name: "CREATE TABLE", Clause: ClauseTables, Advice: "write CREATE TABLE name (columns) STRICT, WITHOUT ROWID"},
	{Name: "CREATE TRIGGER", Clause: ClauseTables, Advice: "do in each transaction that writes the table what the trigger would do", Example: "create trigger tr after update on posts begin update posts set views = 0 where id = new.id; end"},
	{Name: "CREATE VIEW", Clause: ClauseTables, Advice: "write its SELECT in each statement, as a common table expression in WITH", Example: "create view v as select id from users where active = 1"},
	{Name: "CREATE VIRTUAL TABLE", Clause: ClauseTables, Advice: "no table does what it does; search with LIKE, or outside the database", Example: "create virtual table f using fts5(body)"},
	{Name: "module argument", Clause: ClauseTables, Advice: "no table does what it does; search with LIKE, or outside the database"},
	{Name: "DROP …", Clause: ClauseTables, Advice: "leave it out; s4ql has no triggers and views", Example: "drop view if exists v"},
	{Name: "TEMP", Clause: ClauseTables, Advice: "leave it out, and drop the table when it is no longer needed, or keep the rows in the application", Example: "create temp table notes (id int primary key) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "table option", Clause: ClauseTables, Advice: "write STRICT, WITHOUT ROWID, each once", Example: "create table notes (id int primary key) strict, strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "empty table option", Clause: ClauseTables, Advice: "write STRICT, WITHOUT ROWID, with one comma between them", Example: "create table notes (id int primary key) , strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "bare name IF after IF NOT EXISTS", Clause: ClauseTables, Advice: "write the name in double quotes", Example: "create table if not exists if (id int primary key) strict, without rowid", Write: []string{`create table if not exists "if" (id int primary key) strict, without rowid`}},
	{Name: "reserved table name", Clause: ClauseTables, Advice: "take a name for a table that begins neither with sqlite_ nor with s4ql_; the tables of SQLite's schema cannot be read, so use CREATE TABLE IF NOT EXISTS, and keep what is created in a table of your own", Example: "select name from sqlite_schema where type = 'table'"},
	{Name: "reserved index name", Clause: ClauseTables, Advice: "take a name that begins neither with sqlite_ nor with s4ql_", Example: "create index sqlite_i on posts (views)", Write: []string{"create index posts_views on posts (views)"}},
	{Name: "name of a virtual table of SQLite", Clause: ClauseTables, Advice: "take another name for a table; the schema cannot be read with SQL", Example: "select name from pragma_table_list"},
	{Name: "index on an expression", Clause: ClauseTables, Advice: "make the value a column that each write sets, and index that", Example: "create index i on users (lower(email))"},
	{Name: "partial index", Clause: ClauseTables, Advice: "leave WHERE out; an index of every row serves the same queries", Example: "create index i on posts (views) where views > 0", Write: []string{"create index i on posts (views)"}},
	{Name: "CREATE INDEX", Clause: ClauseTables, Advice: "write CREATE INDEX name ON table (columns)"},
	{Name: "DEFAULT of another type than its column", Clause: ClauseTables, Advice: storedType, Example: "create table notes (id int primary key, price real not null default 0) strict, without rowid", Write: []string{"create table notes (id int primary key, price real not null default 0.0) strict, without rowid"}},
	{Name: "TRUE or FALSE", Clause: ClauseWhere, Advice: "write 1 for TRUE and 0 for FALSE, and 1 = 1 or 1 = 0 where it is the whole condition", Example: "select id from users where active = true"},
	{Name: "name after DEFAULT", Clause: ClauseTables, Advice: "write a text in single quotes", Example: "create table notes (id int primary key, s text default active) strict, without rowid", Write: []string{"create table notes (id int primary key, s text default 'active') strict, without rowid"}},
	{Name: "second DEFAULT", Clause: ClauseTables, Advice: "write the last one alone", Example: "create table notes (id int primary key, b int default 1 default 2) strict, without rowid", Write: []string{"create table notes (id int primary key, b int default 2) strict, without rowid"}},
	{Name: "AND in a DEFAULT", Clause: ClauseTables, Advice: "write the value that the condition gives, 1 or 0", Example: "create table notes (id int primary key, b int default (1 and 1)) strict, without rowid", Write: []string{"create table notes (id int primary key, b int default 1) strict, without rowid"}},
	{Name: "comparison in a DEFAULT", Clause: ClauseTables, Advice: "write the value that the comparison gives, 1 or 0", Example: "create table notes (id int primary key, b int default (1 = 1)) strict, without rowid", Write: []string{"create table notes (id int primary key, b int default 1) strict, without rowid"}},
	{Name: "-> or ->> in a DEFAULT", Clause: ClauseTables, Example: "create table notes (id int primary key, a text default ('{}' -> '$.a')) strict, without rowid"},
	{Name: "function of JSON in a DEFAULT", Clause: ClauseTables, Example: "create table notes (id int primary key, a text default (json_extract('{\"a\":1}', '$.a'))) strict, without rowid"},
	{Name: "aggregate in a DEFAULT", Clause: ClauseTables, Advice: "read the value first, and give it in the INSERT, " + inTransaction},
	{Name: "subquery in a DEFAULT", Clause: ClauseTables, Advice: "read the value first, and give it in the INSERT, " + inTransaction},
	{Name: "join in DEFAULT", Clause: ClauseTables, Advice: "read the value first, and give it in the INSERT, " + inTransaction},
	{Name: "function that a DEFAULT does not take", Clause: ClauseTables, Advice: "give the value in each INSERT"},
	{Name: "DEFAULT of more than 10,000 literals, operators, and calls", Clause: ClauseTables, Advice: "give the value in each INSERT"},
	{Name: "DEFAULT", Clause: ClauseTables, Advice: "write DEFAULT and a literal, or an expression in parentheses"},
	{Name: "ALTER TABLE DROP CONSTRAINT, since no table has a constraint with a name", Clause: ClauseTables, Advice: "leave it out"},

	{Name: "ALTER TABLE …", Clause: ClauseTables, Example: "alter table users rename to people"},
	{Name: "ALTER TABLE", Clause: ClauseTables, Advice: "write ALTER TABLE table ADD COLUMN column type; for any other change, " + rebuild},
	{Name: "ALTER COLUMN", Clause: ClauseTables, Advice: rebuild},
	{Name: "RENAME COLUMN", Clause: ClauseTables, Advice: rebuild},
	{Name: "RENAME TO", Clause: ClauseTables, Advice: rebuild},
	{Name: "ADD CHECK", Clause: ClauseTables, Advice: "leave it out, and check the value in the application before the write"},
	{Name: "ADD COLUMN", Clause: ClauseTables, Advice: "write ALTER TABLE table ADD COLUMN column type"},
	{Name: "CONSTRAINT name of …", Clause: ClauseTables, Example: "create table notes (id int, constraint pk primary key (id)) strict, without rowid", Write: []string{"create table notes (id int, primary key (id)) strict, without rowid"}},
	{Name: "DEFAULT of values of several types", Clause: ClauseTables, Example: "create table notes (id int primary key, r real default (coalesce(null, 1, 1.5))) strict, without rowid"},
	{Name: "PRIMARY KEY on the columns of a UNIQUE", Clause: ClauseTables, Example: "create table notes (a int, unique (a), primary key (a)) strict, without rowid", Write: []string{"create table notes (a int, primary key (a)) strict, without rowid"}},
	{Name: "PRIMARY KEY", Clause: ClauseTables, Advice: "write PRIMARY KEY after the type of its column, or PRIMARY KEY (columns) after the columns"},
	{Name: "UNIQUE INDEX on an expression", Clause: ClauseTables, Example: "create unique index i on users (lower(email))"},
	{Name: "partial UNIQUE INDEX", Clause: ClauseTables, Example: "create unique index i on users (email) where active = 1"},
	{Name: "UNIQUE on …", Clause: ClauseTables, Example: "create table notes (id int primary key, unique (id)) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "UNIQUE", Clause: ClauseTables, Advice: "write UNIQUE after the type of its column, or UNIQUE (columns) after the columns"},
	{Name: "column name", Clause: ClauseTables, Advice: "write the bare name of a column"},
	{Name: "column list", Clause: ClauseWrites, Advice: "write the names of the columns in parentheses, with commas between them"},
	{Name: "DROP", Clause: ClauseTables, Advice: "write DROP TABLE name or DROP INDEX name"},
	{Name: "RETURNING clause", Clause: ClauseWrites, Advice: "write RETURNING with columns, *, and expressions of the table"},
	{Name: "row of VALUES", Clause: ClauseWrites, Advice: "write the values of each row in parentheses, with commas between the rows"},
	{Name: "assignment", Clause: ClauseWrites, Advice: "write column = value for each column"},

	// Writes.
	{Name: "INSERT OR IGNORE", Clause: ClauseWrites, Example: "insert or ignore into tags (id, post_id, tag) values (1, 9, 'x')"},
	{Name: "INSERT OR REPLACE", Clause: ClauseWrites, Example: "insert or replace into tags (id, post_id, tag) values (1, 9, 'x')", Write: []string{"insert into tags (id, post_id, tag) values (1, 9, 'x') on conflict (id) do update set post_id = excluded.post_id, tag = excluded.tag"}},
	{Name: "REPLACE", Clause: ClauseWrites, Example: "replace into tags (id, post_id, tag) values (1, 9, 'x')", Write: []string{"insert into tags (id, post_id, tag) values (1, 9, 'x') on conflict (id) do update set post_id = excluded.post_id, tag = excluded.tag"}},
	{Name: "INSERT OR …", Clause: ClauseWrites, Example: "insert or abort into tags (id, post_id, tag) values (9, 9, 'x')", Write: []string{"insert into tags (id, post_id, tag) values (9, 9, 'x')"}},
	{Name: "REPLACE with ON CONFLICT", Clause: ClauseWrites},
	{Name: "INSERT with SELECT", Clause: ClauseWrites, Example: "insert into tags (id, post_id, tag) select id + 100, id, title from posts where views > 5", Write: []string{"select id + 100 as n, id, title from posts where views > 5", "insert into tags (id, post_id, tag) values (101, 1, 'One'), (103, 3, 'Three')"}},
	{Name: "DEFAULT VALUES", Clause: ClauseWrites, Example: "insert into tags default values"},
	{Name: "UPDATE OR", Clause: ClauseWrites, Advice: "leave out OR ABORT, which an UPDATE does anyway; " + noneKnown + "read the rows with a SELECT and update each by its primary key, in one transaction: for OR IGNORE, leave out the ones that would break a key or a NOT NULL; for OR REPLACE, write none of the rows where one gives NULL to a column that takes none and has no default other than NULL, and otherwise delete the rows in their way first, and write the default for such a NULL; for OR FAIL, stop at the first that fails; and for OR ROLLBACK, roll back then", Example: "update or ignore tags set post_id = 5 where id = 1", Write: []string{"select id from tags where id = 1", "update tags set post_id = 5 where id = 1"}},
	{Name: "FROM clause", Clause: ClauseWrites, Advice: noneKnown + "read the keys and the values with a SELECT that joins the tables, and update each row by its primary key, in one transaction, or test the key with IN of a subquery", Example: "update posts set views = 0 from users where users.id = posts.user_id and users.active = 1", Write: []string{"update posts set views = 0 where user_id in (select id from users where active = 1)"}},
	{Name: "WITH clause", Clause: ClauseWrites, Example: "with x as (select id from users where active = 0) delete from posts where user_id in (select id from x)", Write: []string{"delete from posts where user_id in (select id from users where active = 0)"}},
	{Name: "SET of a list of columns", Clause: ClauseWrites, Advice: "write a = 1, b = 2 for (a, b) = (1, 2)", Example: "update posts set (views, title) = (1, 'x') where id = 1"},
	{Name: "SET beyond SQLite's limit", Clause: ClauseWrites, Advice: shorter},
	{Name: "column named twice", Clause: ClauseWrites, Advice: "name each column once; SQLite takes the first value in an INSERT and the last one in SET", Example: "update tags set tag = 'x', tag = 'y' where id = 1", Write: []string{"update tags set tag = 'y' where id = 1"}},
	{Name: "column named twice in GROUP BY", Clause: ClauseGroup, Example: "select user_id, count(*) from posts group by user_id, user_id", Write: []string{"select user_id, count(*) from posts group by user_id"}},
	{Name: "column named twice in ORDER BY", Clause: ClauseOrder, Example: "select id from users order by name, id, name", Write: []string{"select id from users order by name, id"}},
	{Name: "column named twice in a …", Clause: ClauseTables, Example: "create table notes (id int primary key, a int, unique (a, a)) strict, without rowid", Write: []string{"create table notes (id int primary key, a int, unique (a)) strict, without rowid"}},
	{Name: "conflict target other than a column", Clause: ClauseWrites, Advice: "name the columns of the primary key or of a unique key alone, in parentheses", Example: "insert into tags values (1, 1, 'x') on conflict (id + 0) do nothing"},
	{Name: "WHERE of a conflict target", Clause: ClauseWrites, Advice: "leave it out; s4ql has no partial index that it could choose", Example: "insert into tags values (1, 1, 'x') on conflict (id) where id > 0 do nothing", Write: []string{"insert into tags values (1, 1, 'x') on conflict (id) do nothing"}},
	{Name: "assignment to a column of the conflict target", Clause: ClauseWrites, Advice: "leave it out where it is excluded.c of the column c itself, which it has already; delete the row and insert another one, " + inTransaction + ", to change a key", Example: "insert into tags values (1, 5, 'x') on conflict (id) do update set id = excluded.id, tag = excluded.tag", Write: []string{"insert into tags values (1, 5, 'x') on conflict (id) do update set tag = excluded.tag"}},
	{Name: "second ON CONFLICT clause", Clause: ClauseWrites, Example: "insert into tags values (1, 1, 'x') on conflict (id) do nothing on conflict (id) do nothing", Write: []string{"insert into tags values (1, 1, 'x') on conflict (id) do nothing"}},
	{Name: "DO UPDATE without a conflict target", Clause: ClauseWrites, Example: "insert into tags values (1, 1, 'x') on conflict do update set tag = 'x'", Write: []string{"insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x'"}},
	{Name: "OR in DO UPDATE", Clause: ClauseWrites, Example: "insert into tags values (1, 1, 'x') on conflict (id) do update set tag = 'x' where tag = 'a' or post_id = 1"},
	{Name: "ON CONFLICT clause", Clause: ClauseTables, Advice: "leave it out of the table, and write ON CONFLICT in the INSERT", Example: "create table notes (id int primary key on conflict replace) strict, without rowid", Write: []string{"create table notes (id int primary key) strict, without rowid"}},
	{Name: "INSERT", Clause: ClauseWrites, Advice: "write INSERT INTO table (columns) VALUES (...)"},
	{Name: "UPDATE", Clause: ClauseWrites, Advice: "write UPDATE table SET c = v WHERE ..."},
	{Name: "DELETE", Clause: ClauseWrites, Advice: "write DELETE FROM table WHERE ..."},

	// The select list.
	{Name: "alias without AS", Clause: ClauseSelect, Advice: "write AS before the alias", Example: "select name n from users"},
	{Name: "alias without AS in RETURNING", Clause: ClauseWrites, Example: "update posts set views = 1 where id = 1 returning id n"},
	{Name: "alias in WHERE", Clause: ClauseSelect, Advice: "write the value of the alias in its place", Example: "select id, lower(name) as n from users where n = 'ann'", Write: []string{"select id, lower(name) as n from users where lower(name) = 'ann'"}},
	{Name: "alias in ON", Clause: ClauseSelect, Advice: "write the value of the alias in its place"},
	{Name: "alias in HAVING", Clause: ClauseSelect, Advice: "write the value of the alias in its place", Example: "select age + 1 as a, count(*) from users group by age having max(a) > 10", Write: []string{"select age + 1 as a, count(*) from users group by age having max(age + 1) > 10"}},
	{Name: "alias in GROUP BY", Clause: ClauseSelect, Advice: "write the value of the alias in its place"},
	{Name: "alias in ORDER BY", Clause: ClauseSelect, Advice: "write the value of the alias as a column of the list with another alias, and order by that"},
	{Name: "alias in an expression of …", Clause: ClauseSelect, Example: "select age + 1 as a, count(*) from users group by age order by max(a), age", Write: []string{"select age + 1 as a, count(*) from users group by age order by max(age + 1), age"}},
	{Name: "alias in a subquery", Clause: ClauseSubqueries, Advice: "leave the alias out, and where the subquery reads it, write its expression in its place", Example: "select id from users where exists (select id as n from posts)", Write: []string{"select id from users where exists (select id from posts)"}},
	{Name: "alias", Clause: ClauseWrites, Advice: "leave the alias out, and name the columns alone", Example: "delete from posts as p where p.id = 1"},
	{Name: "* and another result column", Clause: ClauseSubqueries, Advice: "select the one column that is compared; SQLite gives an error too", Example: "select id from posts where user_id = (select *, id from users)"},
	{Name: "* beside an aggregate", Clause: ClauseGroup, Advice: noneKnown + "SQLite gives an arbitrary row of the table; read the rows and the aggregate in two statements of one transaction", Example: "select *, count(*) from users", Write: []string{"select * from users", "select count(*) from users"}},
	{Name: "* of a table", Clause: ClauseSubqueries, Advice: "write * alone", Example: "select id from users where exists (select posts.* from posts where views > 5)", Write: []string{"select id from users where exists (select * from posts where views > 5)"}},
	{Name: "* of a table in RETURNING", Clause: ClauseWrites},
	{Name: "* with GROUP BY", Clause: ClauseGroup, Advice: "name each column of the table in the list and in GROUP BY", Example: "select *, count(*) from tags group by id", Write: []string{"select id, post_id, tag, count(*) from tags group by id, post_id, tag"}},
	{Name: "* as an argument", Clause: ClauseExpressions, Advice: "name a column; only count takes *", Example: "select hex(*) from users"},
	{Name: "SELECT without FROM", Clause: ClauseSubqueries, Advice: "leave the condition out if it is EXISTS, which such a subquery always meets, or write the value in place of the subquery", Example: "select id from users where exists (select 1)", Write: []string{"select id from users"}},
	{Name: "SELECT DISTINCT of …", Clause: ClauseSelect},
	{Name: "DISTINCT or ALL", Clause: ClauseSelect, Advice: "leave it out"},
	{Name: "DISTINCT with …", Clause: ClauseSelect},
	{Name: "DISTINCT in …", Clause: ClauseGroup},
	{Name: "ALL in a call", Clause: ClauseGroup},
	{Name: "result column other than a column or *", Clause: ClauseSubqueries, Advice: runFirst, Example: "select id from posts where views = (select age - 26 from users where id = 'u1')", Write: []string{"select age - 26 as v from users where id = 'u1'", "select id from posts where views = 4"}},
	{Name: "SELECT", Clause: ClauseSelect, Advice: "write SELECT with a list of columns or *"},
	{Name: "column", Clause: ClauseSelect, Advice: "write the bare name of a column"},
	{Name: "number", Clause: ClauseParameters, Advice: "write it in decimal digits"},
	{Name: "result column", Clause: ClauseSelect, Advice: "write a column, an expression, or *"},

	// FROM and joins.
	{Name: "comma join", Clause: ClauseFrom, Advice: "write JOIN with the condition that ties the tables in ON, which compares a column of the later table by = with one of an earlier table", Example: "select p.id, u.name from posts as p, users as u where u.id = p.user_id"},
	{Name: "USING clause", Clause: ClauseFrom, Advice: "write ON a.c = b.c for USING (c), name the first table before c where it stands alone, and write the columns in place of *", Example: "select posts.id, tag from posts join tags using (id)"},
	{Name: "NATURAL join", Clause: ClauseFrom, Advice: "write JOIN with ON a.c = b.c for each column c that both tables have, name a table before those columns, and write the columns in place of *", Example: "select id, title, tag from posts natural join tags", Write: []string{"select posts.id, title, tag from posts join tags on posts.id = tags.id"}},
	{Name: "RIGHT join", Clause: ClauseFrom, Example: "select u.id, p.title from posts as p right join users as u on p.user_id = u.id"},
	{Name: "RIGHT join after another join", Clause: ClauseFrom},
	{Name: "FULL join", Clause: ClauseFrom, Advice: noneKnown + "run a LEFT JOIN, and then one with the tables the other way round WHERE the primary key of the first table IS NULL, in one transaction, and take the rows of both", Example: "select u.id as u, p.id as p from posts as p full join users as u on p.user_id = u.id", Write: []string{"select u.id as u, p.id as p from posts as p left join users as u on p.user_id = u.id", "select u.id as u, p.id as p from users as u left join posts as p on p.user_id = u.id where p.id is null"}},
	{Name: "join without ON", Clause: ClauseFrom, Advice: "write ON with a condition that compares a column of the later table by = with one of an earlier table; for every pair of rows, read each table in a statement of its own, and pair them in the application", Example: "select p.id, u.name from posts as p cross join users as u where u.id = p.user_id"},
	{Name: "join without a lookup on …", Clause: ClauseFrom, Example: "select p.id, q.id as q from posts as p join posts as q on q.views = p.views", Write: []string{"create index posts_views on posts (views)", "select p.id, q.id as q from posts as p join posts as q on q.views = p.views"}},
	{Name: "left join without a lookup on …", Clause: ClauseFrom},
	{Name: "ON that names …, a table after its join", Clause: ClauseFrom},
	{Name: "ON of a left join that names …, a table after its join", Clause: ClauseFrom},
	{Name: "join in parentheses", Clause: ClauseFrom, Advice: "write the joins without the parentheses, in the order of the text", Example: "select p.id from (posts as p join users as u on u.id = p.user_id)", Write: []string{"select p.id from posts as p join users as u on u.id = p.user_id"}},
	{Name: "LEFT JOIN of a join in parentheses", Clause: ClauseFrom},
	{Name: "join operator", Clause: ClauseFrom, Advice: "write JOIN, INNER JOIN, CROSS JOIN, or LEFT JOIN", Example: "select p.id from posts as p outer join users as u on u.id = p.user_id"},
	{Name: "combination of join operators", Clause: ClauseFrom, Advice: "write JOIN, INNER JOIN, CROSS JOIN, or LEFT JOIN", Example: "select p.id from posts as p inner left join users as u on u.id = p.user_id"},
	{Name: "join in …", Clause: ClauseSubqueries, Advice: runFirst},
	{Name: "join of more than 8 tables", Clause: ClauseFrom},
	{Name: "join", Clause: ClauseFrom, Advice: "read the rows of the join in a SELECT of its own, and pass their keys to the statement"},
	{Name: "ON clause", Clause: ClauseFrom, Advice: "write its condition in WHERE", Example: "select id from users on id = 'u1'", Write: []string{"select id from users where id = 'u1'"}},
	{Name: "INDEXED BY", Clause: ClauseFrom, Advice: "leave it out; s4ql chooses the index", Example: "select id from posts indexed by posts_user where user_id = 'u1'"},
	{Name: "NOT INDEXED", Clause: ClauseFrom, Advice: "leave it out; s4ql chooses the index", Example: "select id from posts not indexed where user_id = 'u1'"},
	{Name: "table-valued function", Clause: ClauseFrom, Advice: noneKnown + "compute the values in the application, and pass each as a parameter of its own, as in IN (?, ?)", Example: "select value from generate_series(1, 2)"},
	{Name: "json_each or json_tree, for which SQL has nothing else", Clause: ClauseFrom, Example: "select value from json_each('[1,2]')"},
	{Name: "schema name", Clause: ClauseFrom, Advice: "leave it out; every table is in one schema", Example: "select id from main.users"},
	{Name: "CTE or subquery in FROM beside another table", Clause: ClauseFrom, Example: "select p.id, u.name from posts as p join (select id, name from users) as u on u.id = p.user_id"},
	{Name: "table", Clause: ClauseFrom, Advice: "name a table"},
	{Name: "subquery in FROM", Clause: ClauseFrom, Advice: runFirst},
	{Name: "subquery in FROM of a subquery", Clause: ClauseSubqueries},

	// Conditions.
	{Name: "BETWEEN", Clause: ClauseWhere, Advice: "write v >= low AND v <= high, and v < low OR v > high for NOT BETWEEN", Example: "select id from posts where views between 5 and 20"},
	{Name: "… in a condition of CASE or iif", Clause: ClauseWhere, Example: "select case when views between 5 and 20 then 'x' else 'y' end as v from posts"},
	{Name: "condition of CASE or iif without a comparison", Clause: ClauseWhere, Example: "select iif(active, 'x', 'y') as v from users"},
	{Name: "TRUE or FALSE as a condition of CASE or iif", Clause: ClauseWhere, Example: "select iif(true, 'x', 'y') as v from users"},
	{Name: "NOT operator before ->, whose text SQLite reads as a number, 0 also for 'true'", Clause: ClauseWhere, Example: "select id from events where not doc -> '$.ok'"},
	{Name: "NOT operator", Clause: ClauseWhere, Advice: "write the opposite of the condition: <> for =, >= for <, NOT IN for IN, and for an AND the opposite of each side with OR", Example: "select id from posts where not (views = 10 or rating is null)"},
	{Name: "IS with a value other than NULL", Clause: ClauseWhere, Advice: "write = and OR ... IS NULL, as in a = ? OR a IS NULL AND ? IS NULL for a IS ?, and a <> 1 OR a IS NULL for a IS NOT 1", Example: "select id from users where age is not 30"},
	{Name: "IS DISTINCT FROM", Clause: ClauseWhere, Advice: "write = and OR ... IS NULL, as in a = ? OR a IS NULL AND ? IS NULL for a IS NOT DISTINCT FROM ?, and a <> 1 OR a IS NULL for a IS DISTINCT FROM 1", Example: "select id from users where age is not distinct from 30"},
	{Name: "NULL test", Clause: ClauseWhere, Advice: "write IS NULL for ISNULL, and IS NOT NULL for NOTNULL and NOT NULL", Example: "select id from users where email notnull"},
	{Name: "value before IS", Clause: ClauseWhere, Advice: "write 1 = 0 for a literal that IS NULL and 1 = 1 for one that IS NOT NULL, or the other way round for NULL itself", Example: "select id from users where null is null", Write: []string{"select id from users where 1 = 1"}},
	{Name: "column reference", Clause: ClauseWhere, Advice: "compare the column with 0, as in active <> 0", Example: "select id from users where active"},
	{Name: "literal", Clause: ClauseWhere, Advice: "write 1 = 1 for a condition that is always true, and 1 = 0 for one that never is", Example: "select id from users where 1"},
	{Name: "parameter", Clause: ClauseWhere, Advice: "compare it with 0, as in ? <> 0", Example: "select id from users where ?"},
	{Name: "function call", Clause: ClauseWhere, Advice: "compare its value, as in f(v) <> 0, or typeof(f(v)) = 'null' for f(v) IS NULL", Example: "select id from users where lower(name) is null"},
	{Name: "CASE", Clause: ClauseWhere, Advice: "compare its value, as in CASE ... END <> 0, or typeof(CASE ... END) = 'null' for a test for NULL"},
	{Name: "CAST", Clause: ClauseWhere, Advice: "compare its value, as in CAST(v AS INTEGER) <> 0, or typeof(CAST(v AS INTEGER)) = 'null' for a test for NULL"},
	{Name: "unary operator", Clause: ClauseWhere, Advice: "compare its value, as in -v <> 0", Example: "select id from posts where -views"},
	{Name: "AND as a value", Clause: ClauseWhere, Advice: "write CASE WHEN a AND b THEN 1 WHEN it is false THEN 0 END, with a WHEN for each side of an OR", Example: "select id, active = 1 and age > 30 as v from users"},
	{Name: "OR as …", Clause: ClauseWhere, Example: "select id, active = 1 or age > 30 as v from users"},
	{Name: "OR in SET", Clause: ClauseWhere, Advice: "write CASE WHEN a THEN 1 WHEN b THEN 1 WHEN both are false THEN 0 END", Example: "update users set active = (age = 30 or age is null)"},
	{Name: "OR in …", Clause: ClauseWhere, Advice: "write CASE WHEN a THEN 1 WHEN b THEN 1 WHEN both are false THEN 0 END"},
	{Name: "comparison as an operand", Clause: ClauseWhere, Advice: "write CASE WHEN a = b THEN 1 WHEN a <> b THEN 0 END in its place", Example: "select sum(active = 1) as n from users"},
	{Name: "condition as a value of CASE or a function", Clause: ClauseWhere, Advice: "write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END in its place"},
	{Name: "value of a condition in parentheses", Clause: ClauseWhere},
	{Name: "IN as an operand", Clause: ClauseWhere, Advice: "write CASE WHEN a IN (...) THEN 1 WHEN a NOT IN (...) THEN 0 END in its place", Example: "select id from users where (id in ('u1', 'u2')) = 1"},
	{Name: "EXISTS as an operand", Clause: ClauseWhere, Advice: "leave the comparison out, as in EXISTS (...) for EXISTS (...) = 1, or " + runFirst, Example: "select id, exists (select id from posts) + 1 as n from users", Write: []string{"select exists (select id from posts) as v", "select id, 2 as n from users"}},
	{Name: "EXISTS", Clause: ClauseWhere, Advice: runFirst},
	{Name: "EXISTS in a sort key", Clause: ClauseWhere, Example: "select count(*) as n from users group by exists (select id from posts where user_id = users.id)", Write: []string{"select count(*) as n from (select exists (select id from posts where user_id = users.id) as e from users) as x group by e"}},
	{Name: "EXISTS in …", Clause: ClauseWhere, Advice: "in SET, select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction", Example: "update users set active = exists (select id from posts where views > 5) where id = 'u1'", Write: []string{"select exists (select id from posts where views > 5) as v", "update users set active = 1 where id = 'u1'"}},
	{Name: "LIKE as an operand", Clause: ClauseWhere},
	{Name: "LIKE in …", Clause: ClauseWhere, Advice: "write CASE WHEN a LIKE b THEN 1 WHEN a NOT LIKE b THEN 0 END in its place", Example: "update users set active = name like 'a%'"},
	{Name: "LIKE", Clause: ClauseWhere, Advice: "write CASE WHEN a LIKE b THEN 1 WHEN a NOT LIKE b THEN 0 END in its place"},
	{Name: "LIKE tested for NULL", Clause: ClauseWhere},
	{Name: "COLLATE beside LIKE", Clause: ClauseWhere},
	{Name: "GLOB", Clause: ClauseWhere, Example: "select id from users where name glob 'A*'", Write: []string{"select id from users where name >= 'A' and name < 'B'"}},
	{Name: "NOT GLOB", Clause: ClauseWhere},
	{Name: "REGEXP, …", Clause: ClauseWhere},
	{Name: "NOT REGEXP, …", Clause: ClauseWhere},
	{Name: "MATCH, …", Clause: ClauseWhere},
	{Name: "NOT MATCH, …", Clause: ClauseWhere},
	{Name: "function like", Clause: ClauseWhere, Example: "select id from users where like('a%', name)"},
	{Name: "row value", Clause: ClauseWhere, Example: "select id from posts where (views, id) > (3, 2)"},
	{Name: "row value before IN", Clause: ClauseWhere},
	{Name: "empty IN list", Clause: ClauseWhere, Example: "select id from users where id in ()"},
	{Name: "WHERE without FROM", Clause: ClauseWhere, Advice: "write FROM (SELECT 1 AS x) AS one before it, which has one row", Example: "select 1 as v where 1 = 1"},
	{Name: "WHERE deeper than SQLite's limit", Clause: ClauseLimits, Advice: "write IN for a long OR of one column, or run it as several statements in one transaction"},
	{Name: "WHERE clause", Clause: ClauseWhere, Advice: "test the rows in the application"},
	{Name: "WHEN", Clause: ClauseWhere, Advice: "write WHEN with a condition and THEN with a value"},
	{Name: "IN …", Clause: ClauseSubqueries, Advice: runFirst, Example: "select id from users where id in (select 'u1')"},
	{Name: "IN", Clause: ClauseWhere, Advice: "write CASE WHEN a IN (...) THEN 1 WHEN a NOT IN (...) THEN 0 END in its place", Example: "update users set active = name in ('Ann', 'bob')"},
	{Name: "IS", Clause: ClauseWhere, Advice: "write CASE WHEN a IS NULL THEN 1 ELSE 0 END in its place", Example: "update users set active = email is null where id = 'u1'"},
	{Name: "subquery in an IN list", Clause: ClauseSubqueries, Example: "select id from users where id in ((select user_id from posts where id = 1), 'u2')", Write: []string{"select id from users where id = (select user_id from posts where id = 1) or id in ('u2')"}},
	{Name: "subquery beside LIKE", Clause: ClauseSubqueries},
	{Name: "HAVING other than a condition", Clause: ClauseGroup, Advice: "compare the value with 0, as in count(*) <> 0, or run an EXISTS in a statement of its own first, in the same transaction, and leave it out or run no statement by its value", Example: "select user_id from posts group by user_id having count(*)"},
	{Name: "HAVING clause", Clause: ClauseGroup, Advice: "write HAVING after GROUP BY, or test an aggregate of the whole table in the application", Example: "select 1 having 1 = 1"},

	// Subqueries.
	{Name: "column with the name of a table", Clause: ClauseSubqueries, Advice: "leave the name of the schema out, and in an index or a key that of the table too", Example: "select main.posts.id from posts"},
	{Name: "correlated subquery in …", Clause: ClauseSubqueries, Example: "select distinct name, (select count(*) from posts where user_id = users.id) as n from users", Write: []string{"select distinct * from (select name, (select count(*) from posts where user_id = users.id) as n from users) as x"}},
	{Name: "DISTINCT of a column outside a subquery", Clause: ClauseSubqueries},
	{Name: "aggregate of columns outside a subquery alone, …", Clause: ClauseSubqueries, Example: "select (select max(users.id) from posts) as v from users", Write: []string{"select max(id) as v from users", "select exists (select id from posts) as posted"}},
	{Name: "subquery", Clause: ClauseSubqueries, Advice: runFirst},
	{Name: "subquery in …", Clause: ClauseSubqueries, Example: "select id from users where id = (select user_id from posts where id = (select post_id from tags where id = 3))", Write: []string{"select post_id from tags where id = 3", "select id from users where id = (select user_id from posts where id = 3)"}},
	{Name: "subquery after a sign", Clause: ClauseSubqueries, Advice: runFirst},
	{Name: "subquery of more than one column", Clause: ClauseSubqueries, Advice: "select the one column that is compared; SQLite gives an error too", Example: "select id from posts where user_id = (select id, name from users where id = 'u1')"},
	{Name: "subquery of * …", Clause: ClauseSubqueries, Advice: "select the one column that is compared; SQLite gives an error too", Example: "select id from users where (select * from posts) = 1"},
	{Name: "second subquery of * of more than one column", Clause: ClauseSubqueries, Advice: "select the one column that is compared; SQLite gives an error too"},
	{Name: "competing …", Clause: ClauseSubqueries, Advice: mistake},
	{Name: "aggregate in a subquery", Clause: ClauseSubqueries, Advice: "leave EXISTS out, since an aggregate without GROUP BY always gives a row, or write (SELECT count(*) FROM ...) > 0 to ask whether there are rows", Example: "select id from users where exists (select count(*) from posts)", Write: []string{"select id from users"}},
	{Name: "GROUP BY clause", Clause: ClauseSubqueries, Advice: "in place of a *, select the columns of GROUP BY and aggregates, the values that a group has; leave GROUP BY out of an EXISTS without HAVING; for another subquery, " + runFirst, Example: "select id from users where exists (select user_id from posts group by user_id)", Write: []string{"select id from users where exists (select user_id from posts)"}},
	{Name: "date or time in the select list of a subquery", Clause: ClauseSubqueries},

	// Aggregates and GROUP BY.
	{Name: "aggregate other than count, min, max, sum, or avg", Clause: ClauseGroup, Advice: noneKnown + "read the rows, ordered by the columns of GROUP BY, and compute group_concat, total, or another aggregate in the application", Example: "select user_id, group_concat(title) from posts group by user_id", Write: []string{"select user_id, title from posts order by user_id, id", "select user_id, count(*) as n from posts group by user_id"}},
	{Name: "FILTER clause", Clause: ClauseGroup, Advice: "write count(CASE WHEN c THEN 1 END) for count(*) FILTER (WHERE c), and sum(CASE WHEN c THEN v END) for sum(v) FILTER (WHERE c)", Example: "select count(*) filter (where active = 1) as n from users"},
	{Name: "FILTER beside …", Clause: ClauseWindows},
	{Name: "column beside an aggregate", Clause: ClauseGroup, Advice: "group by the column, or read it in a statement of its own: SQLite gives it from an arbitrary row, or for one min or max from the row that has it, which ORDER BY with the primary key and LIMIT 1 gives, without a row where there is none to read", Example: "select id, max(views) from posts", Write: []string{"select id, views from posts where views is not null order by views desc, id limit 1"}},
	{Name: "column outside GROUP BY", Clause: ClauseGroup, Advice: "add the column to GROUP BY where the others decide it, read its min or max, or write the value of an alias in place of the alias in HAVING", Example: "select user_id, count(*) as n from posts group by user_id having n > 1", Write: []string{"select user_id, count(*) as n from posts group by user_id having count(*) > 1"}},
	{Name: "aggregate without FROM", Clause: ClauseGroup, Advice: "write its value, which is that of one row: 1 for count(*), and v for max(v)", Example: "select count(*) as n", Write: []string{"select 1 as n"}},
	{Name: "second aggregate …", Clause: ClauseGroup, Advice: mistake, Example: "select min(age) from users where min(age) = 1 and min(age) = 2"},
	{Name: "duplicate aggregate with randomblob", Clause: ClauseGroup, Advice: "write the aggregate once, and read its value twice in the application"},
	{Name: "count without *", Clause: ClauseGroup, Advice: "write count(*)", Example: "select count() as n from users", Write: []string{"select count(*) as n from users"}},
	{Name: "values of several types in …", Clause: ClauseTypes, Example: "select max(iif(views > 5, 1, 'x')) as v from posts"},
	{Name: "values of several types beside …", Clause: ClauseTypes},
	{Name: "integers and reals in …", Clause: ClauseTypes},
	{Name: "ORDER BY other than a GROUP BY column", Clause: ClauseOrder, Advice: "order by a column of GROUP BY, an aggregate, or the alias of a value of the select list", Example: "select user_id, count(*) as n from posts group by user_id order by n + 1, user_id", Write: []string{"select user_id, count(*) as n from posts group by user_id order by n, user_id"}},
	{Name: "ORDER BY with an aggregate", Clause: ClauseOrder, Advice: "leave it out; an aggregate without GROUP BY gives one row, and none under LIMIT 0 or an OFFSET of 1 or more, for which no statement is needed", Example: "select count(*) as n from users order by id"},
	{Name: "ORDER BY an aggregate …", Clause: ClauseOrder, Advice: "add LIMIT 1 to the scalar subquery, and the column of GROUP BY to its ORDER BY; SQLite takes its first row", Example: "select id from users where id = (select user_id from posts group by user_id order by count(*) desc)", Write: []string{"select id from users where id = (select user_id from posts group by user_id order by count(*) desc, user_id limit 1)"}},
	{Name: "value in GROUP BY", Clause: ClauseGroup, Example: "select count(*) as n from users group by 'x'"},
	{Name: "randomblob in …", Clause: ClauseExpressions},
	{Name: "parentheses in …", Clause: ClauseOrder, Example: "select id from users order by (name), id"},
	{Name: "position in …", Clause: ClauseOrder},

	// ORDER BY and LIMIT.
	{Name: "expression in ORDER BY", Clause: ClauseOrder, Example: "select id from users order by lower(name), id"},
	{Name: "value in ORDER BY", Clause: ClauseOrder},
	{Name: "ORDER BY without FROM", Clause: ClauseOrder, Advice: "leave it out; there is one row", Example: "select 1 as n order by n"},
	{Name: "ORDER BY without LIMIT in …", Clause: ClauseOrder},
	{Name: "ORDER BY clause", Clause: ClauseGroup, Advice: "leave it out of a call; the order changes no count, min, or max, and no sum of integers that does not overflow on its way, and a sum or avg of reals is rounded in the order of the rows, so read the rows in the order that you want and add them in the application where that matters", Example: "select max(views order by id) as n from posts", Write: []string{"select max(views) as n from posts"}},
	{Name: "ORDER BY record over the length limit …", Clause: ClauseLimits, Advice: "leave a long column out of the ORDER BY and the select list, and read it by the primary key"},
	{Name: "ORDER BY …", Clause: ClauseOrder, Example: "select distinct name from users order by created"},
	{Name: "ordering term", Clause: ClauseOrder, Advice: "order by a column of the select list"},
	{Name: "NULLS FIRST or NULLS LAST", Clause: ClauseOrder, Advice: "leave out ASC NULLS FIRST and DESC NULLS LAST, which SQLite's order has already, and order by whether the value is NULL first for the other two", Example: "select id from users order by age asc nulls last, id"},
	{Name: "NULLS FIRST or NULLS LAST in a window", Clause: ClauseWindows},
	{Name: "OFFSET", Clause: ClauseOrder, Advice: "read the page after the last row that the application has, as in WHERE id > ? ORDER BY id LIMIT 10 with its key, or number the rows with row_number() in a subquery in FROM", Example: "select id from users order by id limit 2 offset 1"},
	{Name: "LIMIT with an aggregate", Clause: ClauseOrder, Advice: "leave it out; an aggregate without GROUP BY gives one row, and none under LIMIT 0 or an OFFSET of 1 or more, for which no statement is needed", Example: "select count(*) as n from users limit 1"},
	{Name: "LIMIT without FROM", Clause: ClauseOrder, Advice: "leave it out; there is one row, and none under LIMIT 0 or an OFFSET of 1 or more, for which no statement is needed", Example: "select 1 as n limit 1"},
	{Name: "LIMIT without ORDER BY on every GROUP BY column", Clause: ClauseOrder, Advice: "add the columns of GROUP BY to the ORDER BY, so that no two groups tie", Example: "select user_id, count(*) as n from posts group by user_id order by n desc limit 1", Write: []string{"select user_id, count(*) as n from posts group by user_id order by n desc, user_id limit 1"}},
	{Name: "LIMIT without ORDER BY", Clause: ClauseOrder, Example: "select id from users limit 2", Write: []string{"select id from users order by id limit 2"}},
	{Name: "LIMIT under an ORDER BY that can tie", Clause: ClauseOrder, Example: "select id from posts order by views desc limit 2", Write: []string{"select id from posts order by views desc, id limit 2"}},
	{Name: "LIMIT on …", Clause: ClauseOrder, Example: "select p.id, u.name from posts as p join users as u on u.id = p.user_id order by p.id limit 2", Write: []string{"select p.id, u.name from posts as p join users as u on u.id = p.user_id order by p.id, u.id limit 2"}},
	{Name: "LIMIT over …", Clause: ClauseOrder},
	{Name: "LIMIT of an expression", Clause: ClauseOrder, Advice: "compute the number in the application, and write it or pass it as a ?", Example: "select id from users order by id limit 1 + 1", Write: []string{"select id from users order by id limit 2"}},
	{Name: "LIMIT other than an integer", Clause: ClauseOrder, Advice: "write an integer, without quotes", Example: "select id from users order by id limit '2'", Write: []string{"select id from users order by id limit 2"}},
	{Name: "negative LIMIT", Clause: ClauseOrder, Advice: "leave LIMIT out, which gives every row", Example: "select id from users order by id limit -1", Write: []string{"select id from users order by id"}},
	{Name: "LIMIT clause", Clause: ClauseOrder, Advice: "leave it out, or read the keys of the rows with a SELECT with LIMIT first, and write them with IN, " + inTransaction},

	// WITH and compound selects.
	{Name: "WITH RECURSIVE", Clause: ClauseWith, Example: "with recursive x as (select id from users) select id from x", Write: []string{"with x as (select id from users) select id from x"}},
	{Name: "CTE that reads itself", Clause: ClauseWith, Example: "with c (id) as (select id from posts where id = 1 union all select p.id from posts as p join c on p.parent = c.id) select id from c"},
	{Name: "CTE in a subquery", Clause: ClauseWith},
	{Name: "part of a CTE that nothing reads", Clause: ClauseWith, Example: "with x as (select id from posts order by id) select id from users where id = 'u1'", Write: []string{"select id from users where id = 'u1'"}},
	{Name: "MATERIALIZED", Clause: ClauseWith, Example: "with x as materialized (select id from users) select id from x", Write: []string{"with x as (select id from users) select id from x"}},
	{Name: "common table expression", Clause: ClauseWith, Advice: "write WITH name AS (SELECT ...) before the SELECT that reads it"},
	{Name: "VALUES …", Clause: ClauseWith, Example: "values (1), (2)", Write: []string{"select 1 as column1 union all select 2"}},
	{Name: "VALUES", Clause: ClauseWith, Advice: "write a SELECT for each row, joined by UNION ALL"},
	{Name: "EXCEPT", Clause: ClauseWith, Example: "select id from users except select user_id from posts", Write: []string{"select distinct id from users where id not in (select user_id from posts)"}},
	{Name: "INTERSECT", Clause: ClauseWith, Example: "select id from users intersect select user_id from posts", Write: []string{"select distinct id from users where id in (select user_id from posts)"}},
	{Name: "compound SELECT …", Clause: ClauseWith, Example: "select id from users where id = (select max(id) from users union all select 'x')"},
	{Name: "compound SELECT", Clause: ClauseWith, Advice: runFirst},
	{Name: "more than five columns of one name in a CTE or a subquery in FROM", Clause: ClauseWith},
	{Name: "UNION of more than 999 columns", Clause: ClauseLimits},

	// Window functions.
	{Name: "row_number over …", Clause: ClauseWindows},
	{Name: "row_number …", Clause: ClauseWindows, Example: "select id, row_number() over (order by views) as n from posts", Write: []string{"select id, row_number() over (order by views, id) as n from posts"}},
	{Name: "count(*) over () in ORDER BY", Clause: ClauseWindows},
	{Name: "window function …", Clause: ClauseWindows, Example: "select id, rank() over (order by views) as n from posts"},
	{Name: "window frame of row_number", Clause: ClauseWindows},
	{Name: "WINDOW clause", Clause: ClauseWindows, Advice: "write the window in the parentheses after OVER", Example: "select id from posts window w as (order by id)", Write: []string{"select id from posts"}},
	{Name: "named window", Clause: ClauseWindows, Example: "select id, row_number() over w as n from posts window w as (order by id)", Write: []string{"select id, row_number() over (order by id) as n from posts"}},
	{Name: "* in row_number", Clause: ClauseWindows},
	{Name: "OVER after …", Clause: ClauseWindows},
	{Name: "OVER clause", Clause: ClauseWindows, Advice: "s4ql has row_number() OVER (... ORDER BY ...) and count(*) OVER () in the select list; compute any other window function in the application"},
	{Name: "aggregate in a window", Clause: ClauseWindows},
	{Name: "aggregate over a window", Clause: ClauseWindows},
	{Name: "aggregate over a window with GROUP BY", Clause: ClauseWindows},
	{Name: "constant …", Clause: ClauseWindows},
	{Name: "expression with …", Clause: ClauseWindows},
	{Name: "window definition", Clause: ClauseWindows, Advice: "write the window in the parentheses after OVER"},
	{Name: "window frame", Clause: ClauseWindows, Advice: "leave it out"},
	{Name: "window", Clause: ClauseWindows, Advice: "write the window in the parentheses after OVER"},
	{Name: "frame bound", Clause: ClauseWindows, Advice: "leave the frame out"},

	// Expressions and functions.
	{Name: "binary operator", Clause: ClauseExpressions, Advice: "write CASE WHEN a = b THEN 1 WHEN a <> b THEN 0 END for a comparison as a value, and a - a / b * b for a % b of integers, and compute &, |, <<, and >> in the application", Example: "select id from posts where id % 2 = 0", Write: []string{"select id from posts where id - id / 2 * 2 = 0"}},
	{Name: "~ operator", Clause: ClauseExpressions, Advice: "write -v - 1 for ~v", Example: "select ~views as v from posts", Write: []string{"select -views - 1 as v from posts"}},
	{Name: "+ sign", Clause: ClauseExpressions, Advice: "leave it out; the value is the same", Example: "select id from posts where +views = 10"},
	{Name: "second sign", Clause: ClauseExpressions, Advice: "leave both out, or keep the minus of - and +", Example: "select id from posts where views = - -10", Write: []string{"select id from posts where views = 10"}},
	{Name: "… after a sign", Clause: ClauseExpressions, Advice: "write the number itself, as in -10, or CAST(v AS INTEGER) in parentheses; -NULL is NULL", Example: "select id from posts where views = -'10'", Write: []string{"select id from posts where views = -10"}},
	{Name: "… in arithmetic", Clause: ClauseTypes, Advice: "write a number without quotes, CAST(v AS INTEGER) or CAST(v AS REAL) for a text or a blob, or NULL in place of an operation with NULL, which gives NULL", Example: "select id from posts where views + '1' = 11", Write: []string{"select id from posts where views + 1 = 11"}},
	{Name: "… in a concatenation", Clause: ClauseTypes, Advice: "write the text in quotes, or CAST(v AS TEXT), or NULL in place of a concatenation with NULL, which gives NULL", Example: "select title || views as v from posts", Write: []string{"select title || cast(views as text) as v from posts"}},
	{Name: "parentheses", Clause: ClauseExpressions, Advice: "leave them out; the value is the same", Example: "select id from users where (id) = 'u1'"},
	{Name: "parentheses around …", Clause: ClauseTables},
	{Name: "parentheses deeper than 100", Clause: ClauseLimits, Advice: "leave out the ones that change nothing"},
	{Name: "function that s4ql does not have", Clause: ClauseExpressions, Example: "select soundex(title) from posts"},
	{Name: "random other than randomblob", Clause: ClauseExpressions, Advice: "draw the number in the application, and pass it as a ?", Example: "select id from users where random() > 0"},
	{Name: "strftime without a format", Clause: ClauseExpressions, Advice: "write a format and 'now', as in strftime('%Y-%m-%d', 'now')", Example: "select strftime()"},
	{Name: "modifier of a date and time function", Clause: ClauseExpressions, Example: "select datetime('now', '-1 day')"},
	{Name: "time value other than 'now'", Clause: ClauseExpressions, Example: "select date('2026-01-01')"},
	{Name: "timediff", Clause: ClauseExpressions},
	{Name: "char without an argument", Clause: ClauseExpressions},
	{Name: "wrong number of arguments", Clause: ClauseExpressions, Advice: "give the function the arguments that it takes; SQLite gives an error too", Example: "select lower(name, 'x') from users"},
	{Name: "type of CAST other than INTEGER, REAL, TEXT, and BLOB", Clause: ClauseExpressions, Example: "select cast(views as varchar) as v from posts", Write: []string{"select cast(views as text) as v from posts"}},
	{Name: "length of randomblob below 1", Clause: ClauseExpressions, Advice: "write a length from 1", Example: "select hex(randomblob(0))"},
	// JSON.
	{Name: "->> without a CAST directly around it", Clause: ClauseExpressions, Example: "select doc ->> '$.kind' as kind from events", Write: []string{"select cast(doc ->> '$.kind' as text) as kind from events"}},
	{Name: "type of CAST around ->> other than TEXT, INTEGER, and REAL", Clause: ClauseExpressions, Example: "select cast(doc ->> '$.n' as numeric) as n from events", Write: []string{"select cast(doc ->> '$.n' as integer) as n from events"}},
	{Name: "CAST of ->> to BLOB", Clause: ClauseExpressions, Example: "select cast(doc ->> '$.kind' as blob) as v from events", Write: []string{"select cast(cast(doc ->> '$.kind' as text) as blob) as v from events"}},
	{Name: "CAST of ->> tested for NULL", Clause: ClauseExpressions, Example: "select id from events where cast(doc ->> '$.kind' as text) is null"},
	{Name: "CAST of -> to TEXT", Clause: ClauseExpressions, Example: "select cast(doc -> '$.tags' as text) as tags from events", Write: []string{"select doc -> '$.tags' as tags from events"}},
	{Name: "CAST of -> to a number", Clause: ClauseExpressions, Example: "select cast(doc -> '$.n' as integer) as n from events", Write: []string{"select cast(doc ->> '$.n' as integer) as n from events"}},
	{Name: "-> as a number, which gives the text of JSON", Clause: ClauseExpressions, Example: "select doc -> '$.n' + 1 as n from events", Write: []string{"select cast(doc ->> '$.n' as integer) + 1 as n from events"}},
	{Name: "-> compared by its order, which is that of the text of JSON, where '10' is below '9'", Clause: ClauseExpressions, Example: "select id from events where doc -> '$.kind' > '\"login\"' and id < 3", Write: []string{"select id from events where cast(doc ->> '$.kind' as text) > 'login' and id < 3"}},
	{Name: "-> compared with another value than a text of JSON in the statement", Clause: ClauseExpressions, Example: "select id from events where doc -> '$.n' = 3"},
	{Name: "-> or ->> after another, which reads JSON within the same document", Clause: ClauseExpressions, Example: "select doc -> '$.user' -> '$.name' as name from events", Write: []string{"select doc -> '$.user.name' as name from events"}},
	{Name: "-> or ->> after ->>, which reads a string as a document of its own", Clause: ClauseExpressions, Example: "select doc ->> '$.raw' -> '$.x' as x from events", Write: []string{"select cast(doc ->> '$.raw' as text) -> '$.x' as x from events"}},
	{Name: "concatenation before -> or ->>, which reads the whole of it as the document", Clause: ClauseExpressions, Example: "select 'kind ' || doc -> '$.kind' as v from events"},
	{Name: "->> as a condition", Clause: ClauseExpressions, Example: "select id from events where doc ->> '$.ok'", Write: []string{"select id from events where cast(doc ->> '$.ok' as integer) <> 0"}},
	{Name: "-> as a condition, whose text SQLite reads as a number, 0 also for 'true'", Clause: ClauseExpressions, Example: "select id from events where doc -> '$.n'", Write: []string{"select id from events where cast(doc ->> '$.n' as integer) <> 0"}},
	{Name: "JSON path that is an integer", Clause: ClauseExpressions, Example: "select doc -> 0 as v from events"},
	{Name: "JSON path that is no string in the statement", Clause: ClauseExpressions, Example: "select doc -> ? as v from events"},
	{Name: "JSON …", Clause: ClauseExpressions, Example: "select doc -> 'kind' as kind from events", Write: []string{"select doc -> '$.kind' as kind from events"}},
	{Name: "json", Clause: ClauseExpressions, Example: "select json(doc) as doc from events", Write: []string{"select doc -> '$' as doc from events"}},
	{Name: "jsonb, SQLite's own binary form of JSON", Clause: ClauseExpressions, Example: "select jsonb(doc) as doc from events"},
	{Name: "json_extract", Clause: ClauseExpressions, Example: "select json_extract(doc, '$.kind') as kind from events", Write: []string{"select cast(doc ->> '$.kind' as text) as kind from events"}},
	{Name: "json_extract of several paths", Clause: ClauseExpressions, Example: "select json_extract(doc, '$.kind', '$.n') as v from events"},
	{Name: "json_type", Clause: ClauseExpressions, Example: "select id from events where json_type(doc, '$.kind') = 'null'", Write: []string{"select id from events where doc -> '$.kind' = 'null'"}},
	{Name: "json_array_length", Clause: ClauseExpressions, Example: "select id from events where json_array_length(doc, '$.tags') = 0 and id = 2", Write: []string{"select id from events where doc -> '$.tags' = '[]' and id = 2"}},
	{Name: "json_valid or json_error_position, for which SQL has nothing else", Clause: ClauseExpressions, Example: "select id from events where json_valid(doc) = 0"},
	{Name: "json_array, json_object, json_quote, or json_pretty, for which SQL has nothing else", Clause: ClauseExpressions, Example: "select json_object('id', id) as v from events"},
	{Name: "json_set, json_insert, json_replace, json_remove, json_patch, or json_array_insert, for which SQL has nothing else", Clause: ClauseExpressions, Example: "update events set doc = json_set(doc, '$.n', 4) where id = 1"},
	{Name: "json_group_array or json_group_object, for which SQL has nothing else", Clause: ClauseExpressions, Example: "select json_group_array(id) as ids from events"},
	{Name: "… as the length of randomblob", Clause: ClauseExpressions, Advice: "write the length as an integer, such as 16", Example: "select hex(randomblob('16')) = ''", Write: []string{"select hex(randomblob(16)) = ''"}},
	{Name: "division by zero", Clause: ClauseExpressions, Advice: "write NULL, which SQLite gives", Example: "select 1 / 0 as v", Write: []string{"select null as v"}},
	{Name: "RAISE", Clause: ClauseExpressions, Advice: "leave it out; only a trigger takes it", Example: "select raise(abort, 'x')"},
	{Name: "text and a blob in a call of instr", Clause: ClauseTypes},
	{Name: "REAL column as a value of CASE …", Clause: ClauseTypes},

	// Names, literals, and parameters.
	{Name: "named parameter", Clause: ClauseParameters, Advice: "write ? for it, and pass the values by position", Example: "select id from users where id = :id"},
	{Name: "numbered parameter", Clause: ClauseParameters, Advice: "write ? for it, and pass the values in the order of the text", Example: "select id from users where id = ?1"},
	{Name: "the named argument …", Clause: ClauseParameters, Advice: "write ? in the statement, and pass the value by position"},
	{Name: "parameter beyond SQLite's limit", Clause: ClauseLimits, Advice: shorter},
	{Name: "name in backticks", Clause: ClauseParameters, Advice: "write the name bare, or in double quotes", Example: "select `id` from users"},
	{Name: "name in brackets", Clause: ClauseParameters, Advice: "write the name bare, or in double quotes", Example: "select [id] from users"},
	{Name: "single-quoted name", Clause: ClauseParameters, Advice: "write the name bare, or in double quotes", Example: "select id as 'key' from users"},
	{Name: "empty name", Clause: ClauseParameters, Advice: "give it a name", Example: `create table "" (id int primary key) strict, without rowid`},
	{Name: "hex literal", Clause: ClauseParameters, Advice: "write it in decimal digits", Example: "select id from posts where views = 0x0A"},
	{Name: "number with a digit separator", Clause: ClauseParameters, Advice: "write it without the _", Example: "select id from posts where views < 1_000"},
	{Name: "integer outside 64 bits", Clause: ClauseParameters, Advice: "write a real, such as 9223372036854775808.0, for a REAL, or an integer of 64 bits", Example: "select id from posts where views < 9223372036854775808"},
	{Name: "infinite real number", Clause: ClauseParameters, Advice: "write IS NOT NULL for a comparison that every number meets", Example: "select id from posts where rating < 1e999", Write: []string{"select id from posts where rating is not null"}},
	{Name: "comment …", Clause: ClauseParameters},
	{Name: "NUL byte", Clause: ClauseParameters, Advice: "leave it out of the statement, and pass such bytes as a blob"},
	{Name: "invalid UTF-8", Clause: ClauseParameters, Advice: "write the statement in UTF-8, and pass other bytes as a blob"},
	{Name: "space …", Clause: ClauseParameters, Advice: "write a plain space, or none"},
	{Name: "second …", Clause: ClauseTables, Example: "create table notes (id int primary key, b int primary key) strict, without rowid"},

	// Types.
	{Name: "NULL compared with …", Clause: ClauseTypes, Advice: "write IS NULL for the rows without a value; a comparison with NULL is true for no row"},
	{Name: "argument …, which is NULL, compared with …", Clause: ClauseTypes, Advice: "write IS NULL for the rows without a value; a comparison with NULL is true for no row"},
	{Name: "argument …, for LIMIT, which takes an integer from 0", Clause: ClauseTypes, Advice: "pass an integer from 0, or leave LIMIT out for every row"},
	{Name: "argument …, which is text that …", Clause: ClauseTypes, Advice: "pass it as a []byte, for a BLOB"},
	{Name: "argument …, which is a real that is not a number", Clause: ClauseTypes, Advice: "pass nil, for NULL"},
	{Name: "argument …, which is an infinite real", Clause: ClauseTypes, Advice: "pass a finite number"},
	{Name: "argument …, which has no value", Clause: ClauseTypes, Advice: "pass nil, for NULL"},
	{Name: "argument …, which is …, for …", Clause: ClauseTypes, Advice: storedType},
	{Name: "argument …, which …", Clause: ClauseTypes, Advice: "pass a value of the type that the place takes"},
	{Name: "argument … of type …", Clause: ClauseTypes, Advice: "pass an integer, a float64, a string, a []byte, or nil"},
	{Name: "… compared with …", Clause: ClauseTypes, Advice: "give both sides one type: 3.0 for 3 beside a REAL, a number without quotes beside a number, a text in quotes beside a TEXT, an argument of the column's type, or CAST(c AS REAL) or CAST(c AS TEXT) for a column of another type", Example: "select id from posts where rating > 3", Write: []string{"select id from posts where rating > 3.0"}},
	{Name: "… in a call of …", Clause: ClauseTypes, Advice: "give each argument the type that the function takes: CAST(v AS TEXT) for a number or a blob in a function of texts, and CAST(v AS INTEGER) or CAST(v AS REAL) for a text in one of numbers", Example: "select lower(views) as v from posts", Write: []string{"select lower(cast(views as text)) as v from posts"}},
	{Name: "the …, whose statement in the cache is longer than the length limit", Clause: ClauseLimits, Advice: "make the statement that creates it smaller"},
	{Name: "the column … of the table …, for which …", Clause: ClauseLimits, Advice: "make the statement that adds the column smaller, such as its DEFAULT"},
	{Name: "the column …, whose default is a CAST, on the table …, which has rows", Clause: ClauseTables},
	{Name: "the column …, which only a table without rows takes, on the table …, whose rows the transaction deleted", Clause: ClauseTables},
	{Name: "… for …", Clause: ClauseTypes, Advice: storedType, Example: "update posts set rating = 5 where id = 1", Write: []string{"update posts set rating = 5.0 where id = 1"}},
	{Name: "… in sum", Clause: ClauseTypes, Advice: "give the aggregate numbers, as in sum(CAST(v AS INTEGER))", Example: "select sum(title) from posts"},
	{Name: "… in avg", Clause: ClauseTypes, Advice: "give the aggregate numbers, as in avg(CAST(v AS REAL))", Example: "select avg(title) from posts", Write: []string{"select avg(cast(title as real)) from posts"}},
	{Name: "… in …", Clause: ClauseTypes, Advice: "give the values one type with a CAST, or leave the call out"},
	{Name: "… as an argument", Clause: ClauseTypes, Advice: "write a text in quotes, CAST(v AS TEXT) for a number or a blob, and NULL in place of the call for NULL", Example: "select lower(5) as v", Write: []string{"select lower('5') as v"}},
	{Name: "… of type … …", Clause: ClauseTypes, Advice: "write a CAST(v AS ...) to the type that the place takes"},
	{Name: "column of values of several types …", Clause: ClauseTypes, Advice: "give the values one type with a CAST"},
	{Name: "real …", Clause: ClauseTypes, Advice: "write a CAST(v AS ...) to the type that the place takes"},
	{Name: "an alias …", Clause: ClauseTypes, Advice: "write a CAST(v AS ...) to the type that the place takes"},
	{Name: "blob …", Clause: ClauseTypes, Advice: "write a CAST(v AS ...) to the type that the place takes"},

	// Limits.
	{Name: "text longer than SQLite's limit", Clause: ClauseLimits, Advice: shorter},
	{Name: "statement beyond a limit of the parser", Clause: ClauseLimits, Advice: shorter},
	{Name: "expression deeper than SQLite's limit", Clause: ClauseLimits, Advice: "compute a part of it in the application, or write it with fewer levels"},
	{Name: "more than …", Clause: ClauseLimits, Advice: shorter},
	{Name: "index beyond SQLite's limit", Clause: ClauseLimits, Advice: "leave out the last columns"},
	{Name: "index …", Clause: ClauseTables, Advice: "leave out the last columns"},
	{Name: "count(DISTINCT) of a value over the length limit", Clause: ClauseLimits},
	{Name: "grouping record over the length limit …", Clause: ClauseLimits, Advice: "leave a long column out of the GROUP BY, and read it by the primary key"},
}

// Advised gives what, which names a form that is refused, with the advice of its entry in [Refusals], unless it
// has advice of its own already.
func Advised(what string) string {
	if strings.Contains(what, "; ") {
		return what
	}
	if r := RefusalOf(what); r != nil && r.Advice != "" {
		return what + "; " + r.Advice
	}
	return what
}

// NotSupported gives an error that matches [ErrNotSupported] for a form that has no offset, with the text of
// the format and its arguments as [fmt.Sprintf] gives it, and its advice, as [Advised] gives it.
func NotSupported(format string, args ...any) error {
	return fmt.Errorf("%w: %v", ErrNotSupported, Advised(fmt.Sprintf(format, args...)))
}

// Plain gives the message of a refusal without the advice of its entry in [Refusals] and without the statement
// of its [Rewrite], which holds the literals of the refused one: what is not supported, with the advice that is
// part of that, and the offset. It gives any other text as it is.
func Plain(message string) string {
	before, what, offset, ok := cutMessage(message)
	if !ok {
		return message
	}
	what, _, _ = strings.Cut(what, "; "+rewriteStart)
	if r := RefusalOf(what); r != nil && r.Advice != "" {
		what = strings.TrimSuffix(what, "; "+r.Advice)
	}
	return before + what + offset
}

// KindOf the refusal with the message: the name of its entry in [Refusals], which holds nothing of the statement,
// or "" for any other text, and whether the message holds a statement to write.
func KindOf(message string) (name string, rewrite bool) {
	_, what, _, ok := cutMessage(message)
	if !ok {
		return "", false
	}
	if r := RefusalOf(what); r != nil {
		name = r.Name
	}
	return name, strings.Contains(what, "; "+rewriteStart)
}

// cutMessage of a refusal into what is before its reason, the reason, and the offset, if it is one.
func cutMessage(message string) (before, what, offset string, ok bool) {
	const start, at = "s4ql: not supported: ", " (at offset "
	i := strings.Index(message, start)
	if i < 0 {
		return "", "", "", false
	}
	before, what = message[:i+len(start)], message[i+len(start):]
	if j := strings.LastIndex(what, at); j >= 0 {
		what, offset = what[:j], what[j:]
	}
	return before, what, offset, true
}

// RefusalOf the name of what, which can go on with advice after "; ", or nil if [Refusals] has none.
func RefusalOf(what string) *Refusal {
	name, _, _ := strings.Cut(what, "; ")
	for i := range Refusals {
		if matches(name, Refusals[i].Name) {
			return &Refusals[i]
		}
	}
	return nil
}

// matches reports whether name is the pattern, in which each … stands for any text.
func matches(name, pattern string) bool {
	first, rest, wild := strings.Cut(pattern, "…")
	if !wild {
		return name == pattern
	}
	if !strings.HasPrefix(name, first) {
		return false
	}
	name = name[len(first):]
	for i := 0; i <= len(name); i++ {
		if matches(name[i:], rest) {
			return true
		}
	}
	return false
}
