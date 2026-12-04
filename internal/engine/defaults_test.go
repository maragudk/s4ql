package engine_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// duo is an instance of the engine and SQLite, which run the same statements.
type duo struct {
	t *testing.T
	i *instance
	o *oracle
}

// newDuo under the length limit, 0 for SQLite's default, with the statements of setup run on both,
// which must succeed.
func newDuo(t *testing.T, limit int, setup ...string) *duo {
	t.Helper()
	d := &duo{t: t, i: newInstanceLimited(t, engine.Options{}, nil, limit), o: newOracle(t)}
	if limit > 0 {
		d.o = newOracleLimited(t, limit)
	}
	for _, src := range setup {
		d.run(src).ok()
	}
	return d
}

// result of a statement that a [duo] ran.
type result struct {
	t   *testing.T
	src string
	got answer
}

// ok fails the test unless the statement succeeded.
func (r result) ok() {
	r.t.Helper()
	is.Equal(r.t, "", r.got.err, r.src)
}

// is fails the test unless the statement failed with the error want, as [answer] writes it.
func (r result) is(want string) {
	r.t.Helper()
	is.Equal(r.t, want, r.got.err, r.src)
}

// run src with args on both, as SQLite binds them, and fail the test unless both give the same
// answer and the same count of changes. A statement that the engine does not support is not run in
// SQLite, and gives the answer "not supported" and its message.
func (d *duo) run(src string, args ...any) result {
	d.t.Helper()
	var got answer
	query := strings.HasPrefix(strings.ToLower(strings.TrimSpace(src)), "select")
	if query {
		got = d.i.queryValues(src, values(args))
	} else {
		got = d.i.execValues(src, values(args))
	}
	if got.err == "not supported" {
		return result{t: d.t, src: src, got: got}
	}
	want := d.o.run(d.t, src, oracleArgs(args)...)
	if !query {
		want.columns, want.rows = "", nil
	}
	is.Equal(d.t, want.String(), got.String(), src)
	changes, _ := d.o.changes(d.t)
	is.Equal(d.t, changes, d.i.changes, "the count of changes after "+src)
	return result{t: d.t, src: src, got: got}
}

// same fails the test unless the engine and SQLite hold the same tables, defaults, and rows, and
// gives the state.
func (d *duo) same() string {
	d.t.Helper()
	want := d.o.state(d.t)
	is.Equal(d.t, want, d.i.state())
	return want
}

// everyDefault is a table with a column for each kind of default, also one that does not take NULL
// with DEFAULT NULL, and columns that take NULL without a default.
const everyDefault = "create table t (k int primary key, i int default -7, g integer not null default 9223372036854775807, " +
	"r real default .5, z real not null default -0.0, s text default 'it''s', b blob default X'aBcD', e text not null default '', " +
	"x blob default x'', u text default null, w int, m int not null default null) strict, without rowid"

func TestEngine_defaults(t *testing.T) {
	t.Run("should create a table with every kind of default, hand the defaults to the log, and have them after a replay and a restart on the same cache", func(t *testing.T) {
		d := newDuo(t, 0, everyDefault)
		want := d.same()
		is.Equal(t, "t (k INT, i INT NULL DEFAULT -7, g INTEGER DEFAULT 9223372036854775807, r REAL NULL DEFAULT real 0.5, "+
			`z REAL DEFAULT real 0, s TEXT NULL DEFAULT "it's", b BLOB NULL DEFAULT x'abcd', e TEXT DEFAULT "", x BLOB NULL DEFAULT x'', `+
			"u TEXT NULL DEFAULT null, w INT NULL, m INT DEFAULT null): \n", want)
		var defaults []string
		for _, c := range readLog(d.i.store) {
			for _, ch := range c.changes {
				for _, column := range ch.GetCreateTable().GetColumns() {
					if column.HasDefault() {
						defaults = append(defaults, column.GetName()+"="+valueText(t, column.GetDefault().GetLiteral()))
					}
				}
			}
		}
		is.Equal(t, `[i=-7 g=9223372036854775807 r=real 0.5 z=real 0 s="it's" b=x'abcd' e="" x=x'' u=null m=null]`, fmt.Sprint(defaults))
		insert := "insert into t (k, m) values (?, 0)"
		d.run(insert, int64(1)).ok()
		for _, empty := range []bool{true, false} {
			d.i.restart(empty, engine.Options{})
			is.Equal(t, d.o.state(t), d.i.state(), fmt.Sprint("after a restart, with an empty cache: ", empty))
		}
		// The engine after the restart fills in the same defaults.
		d.run(insert, int64(2)).ok()
		d.same()
	})

	t.Run("should store the default of each column that the list of an insert leaves out, NULL where it has none, and an explicit NULL as NULL", func(t *testing.T) {
		d := newDuo(t, 0, everyDefault)
		d.run("insert into t (k, m) values (1, 0)").ok()
		d.run("insert into t (m, k, i, s, u) values (0, 2, null, ?, ?)", nil, "u").ok()
		d.run("insert into t (k, r, w, m, x) values (?, ?, 4, 5, ?)", int64(3), 1.5, []byte{}).ok()
		d.run("insert into t values (4, 1, 2, 3.5, 4.5, 'a', x'01', 'b', x'02', 'c', 5, 6)").ok()
		d.run("insert into t (k, m, b, e) values (5, 1, null, 'v')").ok()
		d.run("select * from t").ok()
		d.run("select z, k from t where z = 0.0 and r = 0.5").ok()
		d.run("select k from t where s = 'it''s' and b = x'abcd' and i = -7").ok()
		is.Equal(t, `t (k INT, i INT NULL DEFAULT -7, g INTEGER DEFAULT 9223372036854775807, r REAL NULL DEFAULT real 0.5, `+
			`z REAL DEFAULT real 0, s TEXT NULL DEFAULT "it's", b BLOB NULL DEFAULT x'abcd', e TEXT DEFAULT "", x BLOB NULL DEFAULT x'', `+
			"u TEXT NULL DEFAULT null, w INT NULL, m INT DEFAULT null): "+
			`1,-7,9223372036854775807,real 0.5,real 0,"it's",x'abcd',"",x'',null,null,0 `+
			`2,null,9223372036854775807,real 0.5,real 0,null,x'abcd',"",x'',"u",null,0 `+
			`3,-7,9223372036854775807,real 1.5,real 0,"it's",x'abcd',"",x'',null,4,5 `+
			`4,1,2,real 3.5,real 4.5,"a",x'01',"b",x'02',"c",5,6 `+
			`5,-7,9223372036854775807,real 0.5,real 0,"it's",null,"v",x'',null,null,1`+"\n", d.same())
	})

	t.Run("should give NOT NULL constraint failed for a default NULL or an explicit NULL in a column that does not take it, naming the first such column in the order of the table, also the key", func(t *testing.T) {
		d := newDuo(t, 0, everyDefault,
			"create table a (k int primary key, x int not null default null, y int not null, z int not null default 1) strict, without rowid",
			"create table b (k text not null default null primary key, v int) strict, without rowid")
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "insert into t (k) values (1)", want: "t.m"},
			{src: "insert into t (k, m, g) values (1, 0, null)", want: "t.g"},
			{src: "insert into t (k, m, z) values (1, 0, ?)", args: []any{nil}, want: "t.z"},
			{src: "insert into a (k) values (1)", want: "a.x"},
			{src: "insert into a (k, y) values (1, 2)", want: "a.x"},
			{src: "insert into a (k, x) values (1, 2)", want: "a.y"},
			{src: "insert into a (k, x, y, z) values (1, 2, 3, null)", want: "a.z"},
			{src: "insert into b (v) values (1)", want: "b.k"},
			{src: "insert into b (k, v) values (null, 1)", want: "b.k"},
		} {
			d.run(c.src, c.args...).is("19/1299: NOT NULL constraint failed: " + c.want)
		}
		d.run("insert into a (k, x, y) values (1, 2, 3)").ok()
		d.run("insert into b (k) values ('a')").ok()
		d.same()
	})

	t.Run("should store a default of the key, and give UNIQUE constraint failed the second time that an insert leaves the key out", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (v text, k int primary key default 7) strict, without rowid",
			"create table u (k real default -0.0 primary key, v int) strict, without rowid")
		d.run("insert into t (v) values ('a')").ok()
		d.run("insert into t (v) values ('b')").is("19/1555: UNIQUE constraint failed: t.k")
		d.run("insert into t (k, v) values (8, 'b')").ok()
		d.run("insert into u (v) values (1)").ok()
		d.run("insert into u (k, v) values (0.0, 2)").is("19/1555: UNIQUE constraint failed: u.k")
		d.run("insert into u (v) values (3)").is("19/1555: UNIQUE constraint failed: u.k")
		d.run("select k from u where k = -0.0").ok()
		is.Equal(t, `t (v TEXT NULL, k INT DEFAULT 7): "a",7 "b",8`+"\nu (k REAL DEFAULT real 0, v INT NULL): real 0,1\n", d.same())
	})

	t.Run("should give string or blob too big for a record that a default makes too long, after NOT NULL and the type, and before UNIQUE", func(t *testing.T) {
		long := strings.Repeat("a", 500)
		d := newDuo(t, 1000,
			"create table t (k int primary key default 1, a text default '"+long+"', c text) strict, without rowid",
			"create table u (k int primary key, a blob default x'"+strings.Repeat("ab", 300)+"', c blob, n int not null default null) strict, without rowid")
		d.run("insert into t (c) values (?)", strings.Repeat("c", 400)).ok()
		d.run("insert into t (k, c) values (2, ?)", strings.Repeat("c", 600)).is("18/18: string or blob too big")
		// The key 1 exists: the record comes first.
		d.run("insert into t (c) values (?)", strings.Repeat("c", 600)).is("18/18: string or blob too big")
		d.run("insert into t (c) values ('c')").is("19/1555: UNIQUE constraint failed: t.k")
		d.run("insert into u (k, c) values (1, ?)", []byte(strings.Repeat("c", 750))).is("19/1299: NOT NULL constraint failed: u.n")
		d.run("insert into u (k, c, n) values (1, ?, 1)", []byte(strings.Repeat("c", 750))).is("18/18: string or blob too big")
		got := d.run("insert into u (k, c, n) values (1, ?, 1)", strings.Repeat("c", 750))
		got.is("not supported")
		is.Equal(t, "s4ql: not supported: argument 1, which is text, for the column u.c of type BLOB", got.got.message)
		d.run("insert into u (k, c, n) values (1, x'00', 1)").ok()
		d.same()
	})

	t.Run("should keep the order of the errors of an insert with defaults in play, each pair of neighbours as SQLite gives it", func(t *testing.T) {
		long := strings.Repeat("a", 500)
		d := newDuo(t, 1000,
			"create table t (k int primary key default 1, a text default '"+long+"', c text, n int not null default null) strict, without rowid",
			"insert into t (k, c, n) values (1, 'c', 1)")
		tooLong := strings.Repeat("x", 1001)
		for _, c := range []struct {
			name, src string
			args      []any
			want      string
		}{
			{name: "a syntax error before no such table", src: "insert into nosuch (k) values (1", want: `1/1: incomplete input`},
			{name: "no such table before a column that the table does not have", src: "insert into nosuch (zz) values (1)", want: "1/1: no such table: nosuch"},
			{name: "a column that the table does not have before the number of values", src: "insert into t (c, zz) values (1)", want: "1/1: table t has no column named zz"},
			{name: "the number of values before a value that is too long", src: "insert into t (c) values (?, ?)", args: []any{tooLong, "b"}, want: "1/1: 2 values for 1 columns"},
			{name: "a value that is too long before NOT NULL of a default", src: "insert into t (c) values (?)", args: []any{tooLong}, want: "18/18: string or blob too big"},
			{name: "NOT NULL of a default before the record that a default makes too long", src: "insert into t (k, c) values (2, ?)", args: []any{strings.Repeat("c", 600)}, want: "19/1299: NOT NULL constraint failed: t.n"},
			{name: "NOT NULL of a default before UNIQUE of the key's default", src: "insert into t (c) values ('c')", want: "19/1299: NOT NULL constraint failed: t.n"},
			{name: "the record that a default makes too long before UNIQUE of the key's default", src: "insert into t (c, n) values (?, 1)", args: []any{strings.Repeat("c", 600)}, want: "18/18: string or blob too big"},
			{name: "UNIQUE of the key's default", src: "insert into t (c, n) values ('c', 1)", want: "19/1555: UNIQUE constraint failed: t.k"},
		} {
			d.run(c.src, c.args...).is(c.want)
		}
		// s4ql's refusal of a value of another type comes after NOT NULL, where SQLite gives NOT NULL,
		// and before the record and UNIQUE, where SQLite would convert the value.
		d.run("insert into t (c) values (1)").is("19/1299: NOT NULL constraint failed: t.n")
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "insert into t (c, n) values (1, 1)"},
			{src: "insert into t (k, c, n) values (2, ?, 'x')", args: []any{strings.Repeat("c", 600)}},
		} {
			got := d.i.execValues(c.src, values(c.args))
			is.Equal(t, "not supported", got.err, c.src)
		}
		is.Equal(t, "19/1555: UNIQUE constraint failed: t.k", d.o.run(t, "insert into t (c, n) values (1, 1)").err)
		is.Equal(t, "19/3091: cannot store TEXT value in INT column t.n", d.o.run(t, "insert into t (k, c, n) values (2, ?, 'x')", strings.Repeat("c", 600)).err)
		d.same()
	})

	t.Run("should give attempt to write a readonly database before every error of a row in a read-only transaction", func(t *testing.T) {
		long := strings.Repeat("a", 500)
		d := newDuo(t, 1000,
			"create table t (k int primary key default 1, a text default '"+long+"', c text, n int not null default null) strict, without rowid",
			"insert into t (k, c, n) values (1, 'c', 1)")
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		d.o.run(t, "pragma query_only = 1")
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "insert into t (c) values ('c')"},
			{src: "insert into t (k, c) values (2, 'c')"},
			{src: "insert into t (c, n) values ('c', 1)"},
			{src: "insert into t (k, c, n) values (2, ?, 1)", args: []any{strings.Repeat("c", 600)}},
			{src: "insert into t (k, c, n) values (2, 'c', 1)"},
			{src: "insert into t (k, c, n) values (2, 1, 1)"},
		} {
			got := d.i.execValues(c.src, values(c.args))
			is.Equal(t, "8/8: attempt to write a readonly database", got.err, c.src)
			is.Equal(t, got.err, d.o.run(t, c.src, oracleArgs(c.args)...).err, c.src)
		}
		// A value that is too long comes before, as SQLite gives it when it binds the value.
		d.run("insert into t (k, c, n) values (2, ?, 1)", strings.Repeat("c", 1001)).is("18/18: string or blob too big")
		is.NotError(t, d.i.c.Commit(t.Context()))
		d.o.run(t, "pragma query_only = 0")
		d.same()
	})

	t.Run("should leave an insert without a list, an update, a delete, and a select as they are", func(t *testing.T) {
		d := newDuo(t, 0, everyDefault)
		d.run("insert into t values (1, null, 2, null, 3.5, null, null, 'e', null, null, null, 4)").ok()
		d.run("insert into t values (2)").is("1/1: table t has 12 columns but 1 values were supplied")
		d.run("update t set i = null, s = null where k = 1").ok()
		d.run("update t set g = null").is("19/1299: NOT NULL constraint failed: t.g")
		d.run("update t set m = null where k = 1").is("19/1299: NOT NULL constraint failed: t.m")
		d.run("update t set e = 'f' where k = 1").ok()
		d.run("select * from t where i is null").ok()
		d.run("insert into t (k, m) values (2, 0)").ok()
		d.run("delete from t where k = 2").ok()
		d.run("select * from t").ok()
		d.same()
	})

	t.Run("should use the defaults of the table as it is in a transaction, also after a roll back, a drop, and a create with other defaults", func(t *testing.T) {
		d := newDuo(t, 0)
		begin := func() {
			is.NotError(t, d.i.c.Begin(t.Context()))
			is.Equal(t, "", d.o.run(t, "begin").err)
		}
		end := func(commit bool) {
			if commit {
				is.NotError(t, d.i.c.Commit(t.Context()))
				is.Equal(t, "", d.o.run(t, "commit").err)
				return
			}
			is.NotError(t, d.i.c.Rollback(t.Context()))
			is.Equal(t, "", d.o.run(t, "rollback").err)
		}
		begin()
		d.run("create table t (k int primary key, v int default 1) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		// A statement that fails is rolled back to its savepoint, and the table keeps its default.
		d.run("insert into t (v) values (2)").is("19/1299: NOT NULL constraint failed: t.k")
		d.run("insert into t (k) values (3)").ok()
		end(true)
		begin()
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int default 2, w text not null default 'w') strict, without rowid").ok()
		d.run("insert into t (k) values (4)").ok()
		d.run("select * from t").ok()
		end(false)
		d.run("insert into t (k) values (5)").ok()
		begin()
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int default 3) strict, without rowid").ok()
		d.run("insert into t (k) values (6)").ok()
		end(true)
		want := d.same()
		is.Equal(t, "t (k INT, v INT NULL DEFAULT 3): 6,3\n", want)
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
	})

	t.Run("should check a create table and an insert with defaults at once, without the database", func(t *testing.T) {
		for _, src := range []string{everyDefault, "insert into t (k, m) values (?, 0)"} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.NotError(t, engine.Check(src, s.Parameters()), src)
		}
		err := engine.Check("create table t (k int primary key, v real default 1) strict, without rowid", 0)
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		is.Equal(t, "s4ql: not supported: DEFAULT of another type than its column (at offset 50)", err.Error())
	})

	t.Run("should refuse as not supported a table that SQLite takes under the length limit and whose statement in the cache is longer than the limit, and go on without it", func(t *testing.T) {
		// Each default of a real in its canonical form, 5e-01, is three bytes longer than .5.
		var columns []string
		for n := range 42 {
			columns = append(columns, fmt.Sprintf("c%v real default.5", n))
		}
		src := "create table t(k int primary key," + strings.Join(columns, ",") + ")strict,without rowid"
		d := newDuo(t, 1000)
		is.Equal(t, "", d.o.run(t, src).err, "SQLite takes the table")
		is.Equal(t, "", d.o.run(t, "drop table t").err)
		got := d.i.exec(src)
		is.Equal(t, "not supported", got.err)
		is.Equal(t, "s4ql: not supported: the table t, whose statement in the cache is longer than the length limit", got.message)
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "not supported", d.i.exec(src).err)
		is.Equal(t, "", d.i.exec("create table u (k int primary key, v real default .5) strict, without rowid").err, "the transaction goes on")
		is.NotError(t, d.i.c.Commit(t.Context()))
		is.Equal(t, "u (k INT, v REAL NULL DEFAULT real 0.5): \n", d.i.state())
	})

	t.Run("should do nothing for a create table if not exists with defaults when the table exists, also with other defaults, and keep it out of the log", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, v int default 1) strict, without rowid")
		d.run("create table if not exists t (k int primary key, v int default 2, w text not null default 'x') strict, without rowid").ok()
		d.run("create table if not exists T (k int primary key default 5) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.run("create table if not exists u (k int primary key, v int not null default 3) strict, without rowid").ok()
		d.run("insert into u (k) values (1)").ok()
		want := d.same()
		is.Equal(t, "t (k INT, v INT NULL DEFAULT 1): 1,1\nu (k INT, v INT DEFAULT 3): 1,3\n", want)
		is.Equal(t, fmt.Sprint([][]string{
			{"create table t (k int primary key, v int default 1) strict, without rowid"},
			{"insert into t (k) values (1)"},
			{"create table if not exists u (k int primary key, v int not null default 3) strict, without rowid"},
			{"insert into u (k) values (1)"},
		}), fmt.Sprint(logAnnotations(t, d.i.store)))
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
	})

	// goqiteTable is the create table of goqite v0.4.0's schema_sqlite.sql, with its columns in its order,
	// cut where a later slice is needed: the defaults of id, created, updated, and timeout are expressions,
	// `('m_' || lower(hex(randomblob(16))))` and `(strftime('%Y-%m-%dT%H:%M:%fZ'))`, which slice 11
	// rejects, so those columns have none and the inserts give them; and goqite's table is STRICT only,
	// where s4ql needs WITHOUT ROWID too. The two literal defaults, `default 0` of received and of
	// priority, are as goqite has them. goqite's trigger, which sets updated after an update, is left out;
	// its index, goqiteIndex, is as goqite has it.
	const goqiteTable = "create table goqite (\n" +
		"  id text primary key,\n" +
		"  created text not null,\n" +
		"  updated text not null,\n" +
		"  queue text not null,\n" +
		"  body blob not null,\n" +
		"  timeout text not null,\n" +
		"  received integer not null default 0,\n" +
		"  priority integer not null default 0\n" +
		") strict, without rowid"
	const goqiteIndex = "create index goqite_queue_priority_created_idx on goqite (queue, priority desc, created)"
	const now = "2026-11-21T12:00:00.000Z"
	// send is goqite's send, without its `returning id`, which [TestConn_returning] runs, and with the id and
	// the times, whose defaults are cut.
	const send = "insert into goqite (id, created, updated, queue, body, timeout, priority) values (?, ?, ?, ?, ?, ?, ?)"

	t.Run("should run goqite's schema as far as slices 1 to 11 take it, and its inserts that leave the columns with defaults out", func(t *testing.T) {
		// glue's migrations apply goqite's schema once: its create table, then its create index.
		d := newDuo(t, 0, goqiteTable, goqiteIndex)
		d.run(send, "m_1", now, now, "jobs", []byte("a"), now, int64(0)).ok()
		d.run(send, "m_2", now, now, "jobs", []byte("b"), now, int64(5)).ok()
		d.run("insert into goqite (id, created, updated, queue, body, timeout) values (?, ?, ?, ?, ?, ?)", "m_3", now, now, "other", []byte("c"), now).ok()
		d.run("select id, received, priority from goqite where queue = ? and timeout <= ? and received < ?", "jobs", now, int64(3)).ok()
		d.run("update goqite set timeout = ?, received = ? where queue = ? and id = ?", "2026-11-21T12:00:30.000Z", int64(1), "jobs", "m_1").ok()
		d.run("delete from goqite where queue = ? and id = ?", "jobs", "m_2").ok()
		d.run("insert into goqite (id, created, updated, queue, body, timeout) values ('m_4', ?, ?, 'jobs', x'', ?)", now, now, now).ok()
		want := d.same()
		is.True(t, strings.Contains(want, "received INTEGER DEFAULT 0, priority INTEGER DEFAULT 0"), want)
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
		d.run(send, "m_5", now, now, "jobs", []byte("e"), now, int64(1)).ok()
		d.run("select id, received, priority from goqite").ok()
		d.same()
	})

	t.Run("should do nothing for goqite's create table with if not exists where the table exists, and keep its defaults", func(t *testing.T) {
		// An extra case, beyond what glue does, which applies the schema once: a schema with IF NOT
		// EXISTS that an application runs again on every start.
		ifNotExists := strings.Replace(goqiteTable, "create table goqite", "create table if not exists goqite", 1)
		d := newDuo(t, 0, ifNotExists, goqiteIndex)
		d.run(send, "m_1", now, now, "jobs", []byte("a"), now, int64(2)).ok()
		d.run(ifNotExists).ok()
		d.run("insert into goqite (id, created, updated, queue, body, timeout) values (?, ?, ?, ?, ?, ?)", "m_2", now, now, "jobs", []byte("b"), now).ok()
		d.run("select id, received, priority from goqite").ok()
		want := d.same()
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
		d.run(ifNotExists).ok()
		d.same()
	})
}

// everyExpression is a table with a default in parentheses of each kind of expression that s4ql has,
// for each type of column that the expression gives: arithmetic of integers for INT and INTEGER,
// arithmetic with a real for REAL, a concatenation and the calls of the text functions for TEXT,
// also on a column that does not take NULL, and a literal alone, which is a literal and no tree,
// for each type, BLOB among them, which no expression gives.
const everyExpression = "create table t (k int primary key, i int default (1 + 2), g integer not null default (-(3 * 4)), " +
	"j int default (7 / 2), h int default (9 - 10 - 1), r real default (1.5 * 2), z real not null default (1 / 2.0), " +
	"q real default (-(0.5 - 1)), s text default ('a' || 'b'), l text default (lower('ABC')), x text not null default (hex(x'00ff')), " +
	"m text default ('m_' || lower(hex(x'00FF'))), p text default ('a' || ('b' || 'c')), n text default ('x'), " +
	"b blob default (x'ab'), c int default (-1), u int default (null), w int) strict, without rowid"

// everyExpressionColumns is the text of the columns of [everyExpression] in a state.
const everyExpressionColumns = `t (k INT, i INT NULL DEFAULT (1 + 2), g INTEGER DEFAULT -((3 * 4)), j INT NULL DEFAULT (7 / 2), ` +
	`h INT NULL DEFAULT ((9 - 10) - 1), r REAL NULL DEFAULT (real 1.5 * 2), z REAL DEFAULT (1 / real 2), ` +
	`q REAL NULL DEFAULT -((real 0.5 - 1)), s TEXT NULL DEFAULT ("a" || "b"), l TEXT NULL DEFAULT lower("ABC"), ` +
	`x TEXT DEFAULT hex(x'00ff'), m TEXT NULL DEFAULT ("m_" || lower(hex(x'00ff'))), p TEXT NULL DEFAULT ("a" || ("b" || "c")), ` +
	`n TEXT NULL DEFAULT "x", b BLOB NULL DEFAULT x'ab', c INT NULL DEFAULT -1, u INT NULL DEFAULT null, w INT NULL): `

// everyExpressionRow is the text of the values that the defaults of [everyExpression] give, after the key.
const everyExpressionRow = `3,-12,3,-2,real 3,real 0.5,real 0.5,"ab","abc","00FF","m_00ff","abc","x",x'ab',-1,null,null`

func TestEngine_defaultExpressions(t *testing.T) {
	// both runs src on the engine and on SQLite, as a query, which gives the rows of a RETURNING, and
	// fails the test unless both give the same answer.
	both := func(t *testing.T, d *duo, src string, args ...any) answer {
		t.Helper()
		got := d.i.queryValues(src, values(args))
		is.Equal(t, d.o.run(t, src, oracleArgs(args)...).String(), got.String(), src)
		return got
	}
	// refused runs src on the engine alone and gives the message of its refusal as not supported.
	refused := func(t *testing.T, d *duo, src string, args ...any) string {
		t.Helper()
		got := d.i.execValues(src, values(args))
		is.Equal(t, "not supported", got.err, src)
		return got.message
	}

	t.Run("should create a table with a default of each kind of expression, hand the trees to the log, and compute the same values after a replay and a restart on the same cache", func(t *testing.T) {
		d := newDuo(t, 0, everyExpression)
		want := d.same()
		is.Equal(t, everyExpressionColumns+"\n", want)
		var defaults []string
		for _, c := range readLog(d.i.store) {
			for _, ch := range c.changes {
				for _, column := range ch.GetCreateTable().GetColumns() {
					if column.HasDefault() {
						defaults = append(defaults, column.GetName()+"="+defaultOf(t, column))
					}
				}
			}
		}
		is.Equal(t, `[i=(1 + 2) g=-((3 * 4)) j=(7 / 2) h=((9 - 10) - 1) r=(real 1.5 * 2) z=(1 / real 2) q=-((real 0.5 - 1)) `+
			`s=("a" || "b") l=lower("ABC") x=hex(x'00ff') m=("m_" || lower(hex(x'00ff'))) p=("a" || ("b" || "c")) n="x" b=x'ab' c=-1 u=null]`, fmt.Sprint(defaults))
		insert := "insert into t (k) values (?)"
		d.run(insert, int64(1)).ok()
		is.Equal(t, everyExpressionColumns+"1,"+everyExpressionRow+"\n", d.same())
		// The log holds the row with the values that the insert computed, so that a replay computes
		// nothing.
		var rows []string
		for _, c := range readLog(d.i.store) {
			for _, ch := range c.changes {
				for _, row := range ch.GetUpsertRows().GetRows() {
					var values []string
					for _, v := range row.GetValues() {
						values = append(values, valueText(t, v))
					}
					rows = append(rows, strings.Join(values, ","))
				}
			}
		}
		is.Equal(t, "1,"+everyExpressionRow, strings.Join(rows, " "))
		for n, empty := range []bool{true, false} {
			// The instance after the restart has the tree alone, from the log or from its cache, and
			// computes the same values from it.
			d.i.restart(empty, engine.Options{})
			is.Equal(t, d.o.state(t), d.i.state(), fmt.Sprint("after a restart, with an empty cache: ", empty))
			d.run(insert, int64(2+n)).ok()
			d.same()
		}
		is.Equal(t, everyExpressionColumns+"1,"+everyExpressionRow+" 2,"+everyExpressionRow+" 3,"+everyExpressionRow+"\n", d.same())
	})

	t.Run("should compute the default of each column that an insert leaves out, for each insert, store a value that it gives, and an explicit NULL as NULL", func(t *testing.T) {
		d := newDuo(t, 0, everyExpression)
		d.run("insert into t (k) values (1)").ok()
		d.run("insert into t (k, i, s, m, r) values (2, null, null, ?, ?)", nil, nil).ok()
		d.run("insert into t (m, k, i, x, q) values ('given', 3, 7, ?, ?)", "X", 1.5).ok()
		d.run("insert into t values (4, 1, 2, 3, 4, 5.5, 6.5, 7.5, 's', 'l', 'x', 'm', 'p', 'n', x'01', 8, 9, 10)").ok()
		d.run("insert into t (k, w, j, h, z, l, p, n, b, c, u) values (5, null, null, null, 2.5, null, null, null, null, null, null)").ok()
		d.run("select * from t").ok()
		d.run("select k from t where i = 3 and g = -12 and j = 3 and h = -2 and r = 3.0 and z = 0.5 and q = 0.5").ok()
		d.run("select k from t where s = 'ab' and l = 'abc' and x = '00FF' and m = 'm_00ff' and p = 'abc'").ok()
		is.Equal(t, everyExpressionColumns+
			"1,"+everyExpressionRow+" "+
			`2,null,-12,3,-2,null,real 0.5,real 0.5,null,"abc","00FF",null,"abc","x",x'ab',-1,null,null `+
			`3,7,-12,3,-2,real 3,real 0.5,real 1.5,"ab","abc","X","given","abc","x",x'ab',-1,null,null `+
			`4,1,2,3,4,real 5.5,real 6.5,real 7.5,"s","l","x","m","p","n",x'01',8,9,10 `+
			`5,3,-12,null,null,real 3,real 2.5,real 0.5,"ab",null,"00FF","m_00ff",null,null,null,null,null,null`+"\n", d.same())
	})

	t.Run("should give the row with its computed defaults to RETURNING, and an explicit NULL as NULL", func(t *testing.T) {
		d := newDuo(t, 0, everyExpression)
		is.Equal(t, "1,"+everyExpressionRow, strings.Join(both(t, d, "insert into t (k) values (1) returning *").rows, " "))
		is.Equal(t, `"m_00ff","m_00ff",2,3`, strings.Join(both(t, d, "insert into t (k) values (2) returning m, m, k, i").rows, " "))
		is.Equal(t, `null,"ab",null`, strings.Join(both(t, d, "insert into t (k, m, i) values (3, ?, null) returning m, s, i", nil).rows, " "))
		is.Equal(t, `"given",-12`, strings.Join(both(t, d, "insert into t (k, m) values (4, 'given') returning m, g").rows, " "))
		d.same()
	})

	t.Run("should store a default that computes -0.0 as the table stores a -0.0 that an insert gives, and give it to RETURNING so", func(t *testing.T) {
		d := newDuo(t, 0, "create table z (k int primary key, r real default (0.0 * -1.0), q real not null default (-(0.0 * 1))) strict, without rowid")
		computed := both(t, d, "insert into z (k) values (1) returning r, q")
		given := both(t, d, "insert into z (k, r, q) values (2, -0.0, ?) returning r, q", math.Copysign(0, -1))
		is.Equal(t, strings.Join(given.rows, " "), strings.Join(computed.rows, " "))
		d.run("select k from z where r = 0.0 and q = -0.0").ok()
		is.Equal(t, "z (k INT, r REAL NULL DEFAULT (real 0 * real -1), q REAL DEFAULT -((real 0 * 1))): 1,real 0,real 0 2,real 0,real 0\n", d.same())
	})

	t.Run("should compute the defaults of the row that an upsert proposes, for its insert, for excluded, and for its RETURNING", func(t *testing.T) {
		d := newDuo(t, 0, everyExpression)
		// No row of the key: the row with its defaults is inserted.
		d.run("insert into t (k) values (1) on conflict (k) do nothing").ok()
		d.run("insert into t (k, s) values (2, 'two') on conflict (k) do update set s = excluded.m").ok()
		is.Equal(t, everyExpressionColumns+"1,"+everyExpressionRow+` 2,3,-12,3,-2,real 3,real 0.5,real 0.5,"two","abc","00FF","m_00ff","abc","x",x'ab',-1,null,null`+"\n", d.same())
		// A row of the key: DO NOTHING leaves it, and DO UPDATE reads the defaults of the proposed row
		// in excluded, in SET and in WHERE.
		d.run("update t set m = 'old', i = 100, s = 'old' where k = 1").ok()
		d.run("insert into t (k) values (1) on conflict (k) do nothing").ok()
		d.run("select m, i, s from t where k = 1").ok()
		d.run("insert into t (k, s) values (1, 'new') on conflict (k) do update set m = excluded.m || '!', i = i + excluded.i, s = excluded.s where excluded.x = '00FF' and excluded.g = -12").ok()
		d.run("select m, i, s from t where k = 1").ok()
		d.run("insert into t (k) values (1) on conflict (k) do update set s = 'never' where excluded.l = 'ABC'").ok()
		d.run("insert into t (k, m) values (1, null) on conflict (k) do update set l = excluded.m, p = excluded.p || excluded.s").ok()
		is.Equal(t, `"m_00ff!",103,"new",null,"abcab"`, strings.Join(both(t, d, "select m, i, s, l, p from t where k = 1").rows, " "))
		is.Equal(t, `1,"m_00ff","00FF"`, strings.Join(both(t, d, "insert into t (k) values (1) on conflict (k) do update set m = excluded.m returning k, m, x").rows, " "))
		is.Equal(t, `7,"m_00ff"`, strings.Join(both(t, d, "insert into t (k) values (7) on conflict (k) do update set m = 'no' returning k, m").rows, " "))
		d.same()
	})

	t.Run("should compute a default of the key, also goqite's form of an id, and give UNIQUE constraint failed the second time that an insert leaves the key out", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (v text, k int primary key default (3 + 4)) strict, without rowid",
			"create table g (id text primary key default ('m_' || lower(hex(x'0123456789ABCDEF'))), body blob not null) strict, without rowid")
		d.run("insert into t (v) values ('a')").ok()
		d.run("insert into t (v) values ('b')").is("19/1555: UNIQUE constraint failed: t.k")
		d.run("insert into t (k, v) values (8, 'b')").ok()
		d.run("insert into t (v) values ('c') on conflict (k) do update set v = v || excluded.v").ok()
		d.run("insert into t (v) values ('d') on conflict (k) do nothing").ok()
		is.Equal(t, `"m_0123456789abcdef"`, strings.Join(both(t, d, "insert into g (body) values (x'01') returning id").rows, " "))
		d.run("insert into g (body) values (x'02')").is("19/1555: UNIQUE constraint failed: g.id")
		d.run("insert into g (id, body) values (null, x'02')").is("19/1299: NOT NULL constraint failed: g.id")
		d.run("select body from g where id = 'm_0123456789abcdef'").ok()
		is.Equal(t, `g (id TEXT DEFAULT ("m_" || lower(hex(x'0123456789abcdef'))), body BLOB): "m_0123456789abcdef",x'01'`+"\n"+
			`t (v TEXT NULL, k INT DEFAULT (3 + 4)): "ac",7 "b",8`+"\n", d.same())
	})

	t.Run("should give SQLite's error for a default that is not constant, after a table of the name and in the order of the text with a column named twice", func(t *testing.T) {
		d := newDuo(t, 0, "create table e (k int primary key) strict, without rowid", "create index x on e (k)")
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "create table t (k int primary key, v int default (k)) strict, without rowid", want: "default value of column [v] is not constant"},
			{src: `create table t (k int primary key, "V w" text default ("k")) strict, without rowid`, want: "default value of column [V w] is not constant"},
			{src: "create table t (k int primary key, v int default (nosuch + 1)) strict, without rowid", want: "default value of column [v] is not constant"},
			{src: "create table t (k int primary key, v text default (lower(k))) strict, without rowid", want: "default value of column [v] is not constant"},
			{src: "create table t (k int primary key, v int default (?)) strict, without rowid", args: []any{int64(1)}, want: "default value of column [v] is not constant"},
			{src: "create table t (k int primary key default (-?), v int default (? + ?)) strict, without rowid", args: []any{int64(1), int64(2), int64(3)}, want: "default value of column [k] is not constant"},
			{src: "create table t (k int primary key, v int default ((select k from e where k = ?))) strict, without rowid", args: []any{int64(1)}, want: "default value of column [v] is not constant"},
			{src: "create table t (k int primary key, v int default (exists (select * from e))) strict, without rowid", want: "default value of column [v] is not constant"},
			// In the order of the text: the first of a column named twice and a default that is not constant.
			{src: "create table t (k int primary key, v int default (k), K int) strict, without rowid", want: "default value of column [v] is not constant"},
			{src: "create table t (k int primary key, K int, v int default (k)) strict, without rowid", want: "duplicate column name: K"},
			{src: "create table t (k int primary key, K int default (k)) strict, without rowid", want: "duplicate column name: K"},
			{src: "create table t (k int primary key, v int default (k), w int default (v)) strict, without rowid", want: "default value of column [v] is not constant"},
			// After a table and an index of the name.
			{src: "create table e (k int primary key, v int default (k)) strict, without rowid", want: "table e already exists"},
			{src: "create table x (k int primary key, v int default (k)) strict, without rowid", want: "there is already an index named x"},
			{src: "create table if not exists t (k int primary key, v int default (k)) strict, without rowid", want: "default value of column [v] is not constant"},
		} {
			d.run(c.src, c.args...).is("1/1: " + c.want)
		}
		// With IF NOT EXISTS and a table of the name, SQLite does not read the columns.
		d.run("create table if not exists e (k int primary key, v int default (k)) strict, without rowid").ok()
		d.run("create table if not exists E (k int primary key, v int default (?)) strict, without rowid", int64(1)).ok()
		is.Equal(t, "e (k INT): \n\"e\": \"x\" (\"k\")\n", d.same())
	})

	t.Run("should give string or blob too big for an argument of a default that is too long, where IF NOT EXISTS finds a table of the name, and SQLite's other errors before it", func(t *testing.T) {
		d := newDuo(t, 1000, "create table e (k int primary key) strict, without rowid")
		long := strings.Repeat("a", 1001)
		// SQLite prepares the statement, which does nothing, and refuses the argument when it binds it.
		d.run("create table if not exists e (k int primary key, v text default (?)) strict, without rowid", long).is("18/18: string or blob too big")
		d.run("create table if not exists e (k int primary key, v blob default (? || ?)) strict, without rowid", "a", []byte(long)).is("18/18: string or blob too big")
		d.run("create table if not exists e (k int primary key, v text default ((select k from e where k = ?))) strict, without rowid", long).is("18/18: string or blob too big")
		d.run("create table if not exists e (k int primary key, v text default (?)) strict, without rowid", long[:1000]).ok()
		// The errors of the names come when SQLite prepares the statement, before it binds.
		d.run("create table e (k int primary key, v text default (?)) strict, without rowid", long).is("1/1: table e already exists")
		d.run("create table t (k int primary key, v text default (?)) strict, without rowid", long).is("1/1: default value of column [v] is not constant")
		d.run("create table if not exists t (k int primary key, v text default (?)) strict, without rowid", long).is("1/1: default value of column [v] is not constant")
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.o.run(t, "begin").err)
		d.run("create table if not exists e (k int primary key, v text default (?)) strict, without rowid", long).is("18/18: string or blob too big")
		is.NotError(t, d.i.c.Rollback(t.Context()))
		is.Equal(t, "", d.o.run(t, "rollback").err)
		is.Equal(t, "e (k INT): \n", d.same())
	})

	t.Run("should take a default of the most nodes that a default has, compute it after a replay and a restart, and refuse one of a node more", func(t *testing.T) {
		// A sum of n ones as a tree of even depth, which SQLite takes, where a chain is too deep for it.
		var sum func(n int) string
		sum = func(n int) string {
			if n == 1 {
				return "1"
			}
			return "(" + sum(n/2) + " + " + sum(n-n/2) + ")"
		}
		d := newDuo(t, 0)
		// 5,000 literals, 4,999 additions, and the negation.
		d.run("create table t (k int primary key, v int default (-" + sum(stmt.MaxDefaultNodes/2) + ")) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		for key, empty := range map[int64]bool{2: true, 3: false} {
			d.i.restart(empty, engine.Options{})
			d.run("insert into t (k) values (?)", key).ok()
		}
		is.True(t, strings.HasSuffix(d.same(), "): 1,-5000 2,-5000 3,-5000\n"), "the rows of the table")
		_, err := d.i.c.Exec(t.Context(), "create table u (k int primary key, v int default ("+sum(stmt.MaxDefaultNodes/2+1)+")) strict, without rowid")
		is.Equal(t, "s4ql: not supported: DEFAULT of more than 10,000 literals, operators, and calls (at offset 49)", fmt.Sprint(err))
	})

	t.Run("should take a default of the most depth that a default has, compute it after a replay and a restart, and refuse one that is a node deeper", func(t *testing.T) {
		// A sum of n ones is n nodes deep, and a concatenation of n texts under a call is n + 1.
		ones := func(n int) string { return strings.TrimSuffix(strings.Repeat("1 + ", n), " + ") }
		texts := func(n int) string { return "lower(" + strings.TrimSuffix(strings.Repeat("'A' || ", n), " || ") + ")" }
		d := newDuo(t, 0)
		d.run("create table t (k int primary key, v int default (" + ones(stmt.MaxDefaultDepth) + "), s text default (" + texts(stmt.MaxDefaultDepth-1) + ")) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		for key, empty := range map[int64]bool{2: true, 3: false} {
			d.i.restart(empty, engine.Options{})
			d.run("insert into t (k) values (?)", key).ok()
		}
		row := `,100,"` + strings.Repeat("a", 99) + `"`
		is.True(t, strings.HasSuffix(d.same(), "): 1"+row+" 2"+row+" 3"+row+"\n"), "the rows of the table")
		for _, src := range []string{
			"create table u (k int primary key, v int default (" + ones(stmt.MaxDefaultDepth+1) + ")) strict, without rowid",
			"create table u (k int primary key, v text default (" + texts(stmt.MaxDefaultDepth) + ")) strict, without rowid",
		} {
			_, err := d.i.c.Exec(t.Context(), src)
			is.Equal(t, "s4ql: not supported: DEFAULT deeper than 100 (at offset "+fmt.Sprint(strings.Index(src, "default (")+len("default "))+")", fmt.Sprint(err))
		}
		is.True(t, !strings.Contains(d.same(), "u ("), "no table u")
	})

	t.Run("should refuse as not supported, when the table is created, a default of another type than its column and an expression that s4ql does not have", func(t *testing.T) {
		d := newDuo(t, 0)
		for _, c := range []struct {
			src, want string
		}{
			{"create table t (k int primary key, v real default (1 + 2)) strict, without rowid", "DEFAULT of another type than its column (at offset 50)"},
			{"create table t (k int primary key, v int default (1 + 2.0)) strict, without rowid", "DEFAULT of another type than its column (at offset 49)"},
			{"create table t (k int primary key, v integer default (1.5)) strict, without rowid", "DEFAULT of another type than its column (at offset 53)"},
			{"create table t (k int primary key, v text default (1 + 2)) strict, without rowid", "DEFAULT of another type than its column (at offset 50)"},
			{"create table t (k int primary key, v blob default ('a' || 'b')) strict, without rowid", "DEFAULT of another type than its column (at offset 50)"},
			{"create table t (k int primary key, v blob default (hex(x'00'))) strict, without rowid", "DEFAULT of another type than its column (at offset 50)"},
			{"create table t (k int primary key, v int default (lower('1'))) strict, without rowid", "DEFAULT of another type than its column (at offset 49)"},
			{"create table t (k int primary key, v text default (upper('a'))) strict, without rowid", "function other than lower, hex, or strftime (at offset 51)"},
			{"create table t (k int primary key, v text default (strftime('%Y'))) strict, without rowid", "function that a DEFAULT does not take (at offset 51)"},
			{"create table t (k int primary key, v blob default (randomblob(16))) strict, without rowid", "function other than lower, hex, or strftime (at offset 51)"},
			{"create table t (k int primary key, v text default (current_timestamp)) strict, without rowid", "current date or time (at offset 51)"},
			{"create table t (k int primary key, v int default (1 = 1)) strict, without rowid", "comparison in a DEFAULT (at offset 50)"},
			{"create table t (k int primary key, v int default (1 and 2)) strict, without rowid", "AND in a DEFAULT (at offset 50)"},
			{"create table t (k int primary key, v int default (1 or 2)) strict, without rowid", "OR in a DEFAULT (at offset 50)"},
			{"create table t (k int primary key, v int default (not 1)) strict, without rowid", "NOT operator (at offset 50)"},
			{"create table t (k int primary key, v int default (1 is null)) strict, without rowid", "IS (at offset 50)"},
			{"create table t (k int primary key, v int default (1 / 0)) strict, without rowid", "division by zero (at offset 54)"},
			{"create table t (k int primary key, v int default ('a' + 1)) strict, without rowid", "string in arithmetic (at offset 50)"},
			{"create table t (k int primary key, v text default ('a' || 1)) strict, without rowid", "number in a concatenation (at offset 58)"},
		} {
			is.Equal(t, "s4ql: not supported: "+c.want, refused(t, d, c.src), c.src)
			// SQLite takes each of them: the refusal is s4ql's own.
			is.Equal(t, "", d.o.run(t, c.src).err, c.src)
			is.Equal(t, "", d.o.run(t, "drop table t").err, c.src)
		}
		is.Equal(t, "", d.i.state())
		// The refusal comes before SQLite's errors of the database, as every refusal of the pass does.
		d.run("create table t (k int primary key) strict, without rowid").ok()
		is.Equal(t, "s4ql: not supported: DEFAULT of another type than its column (at offset 50)",
			refused(t, d, "create table t (k int primary key, v real default (1 + 2)) strict, without rowid"))
	})

	t.Run("should give s4ql's evaluation error for a default that it cannot compute, naming the column, where the insert leaves the column out, and store nothing", func(t *testing.T) {
		const table = "create table t (k int primary key, o int default (9223372036854775807 + 1), n int default (-(-9223372036854775807 - 1)), " +
			"d int default (1 / (1 - 1)), z real default (1.5 / (2 - 2)), f real default (1e308 * 10.0), w int) strict, without rowid"
		for _, c := range []struct {
			columns, values string
			kind            error
			want            string
		}{
			{"k", "1", expr.ErrOverflow, "s4ql: integer overflow in + in the DEFAULT of the column t.o"},
			{"k, o", "1, 2", expr.ErrOverflow, "s4ql: integer overflow in - in the DEFAULT of the column t.n"},
			{"k, o, n", "1, null, null", expr.ErrDivisionByZero, "s4ql: division by zero in / in the DEFAULT of the column t.d"},
			{"d, k, o, n", "3, 1, 2, 3", expr.ErrDivisionByZero, "s4ql: division by zero in / in the DEFAULT of the column t.z"},
			{"k, o, n, d, z", "1, 2, 3, 4, 5.5", expr.ErrNotFinite, "s4ql: real result that is not finite in * in the DEFAULT of the column t.f"},
		} {
			d := newDuo(t, 0, table)
			for _, rest := range []string{"", " on conflict (k) do nothing", " on conflict (k) do update set w = 1", " returning k"} {
				src := "insert into t (" + c.columns + ") values (" + c.values + ")" + rest
				_, err := d.i.c.Exec(t.Context(), src)
				is.True(t, errors.Is(err, expr.ErrEvaluation), src)
				is.True(t, errors.Is(err, c.kind), src)
				is.Equal(t, c.want, err.Error(), src)
				de, ok := errors.AsType[*engine.DefaultError](err)
				is.True(t, ok, src)
				is.Equal(t, "t", de.Table)
				is.Equal(t, c.want[strings.LastIndex(c.want, ".")+1:], de.Column)
			}
			is.Equal(t, "", d.i.execValues("insert into t (k, o, n, d, z, f) values (1, 2, 3, 4, 5.5, 6.5)", nil).err)
			is.Equal(t, "", d.i.execValues("insert into t (k, o, n, d, z, f) values (2, null, null, null, null, null)", nil).err)
			is.True(t, strings.HasSuffix(d.i.state(), "): 1,2,3,4,real 5.5,real 6.5,null 2,null,null,null,null,null,null\n"), d.i.state())
		}
		// SQLite computes each of them: a real for the overflow, which its column refuses, NULL for the
		// division by zero, and an infinity.
		o := newOracle(t)
		is.Equal(t, "", o.run(t, table).err)
		is.Equal(t, "19/3091: cannot store REAL value in INT column t.o", o.run(t, "insert into t (k) values (1)").err)
		is.Equal(t, "19/3091: cannot store REAL value in INT column t.n", o.run(t, "insert into t (k, o) values (1, 2)").err)
		is.Equal(t, "", o.run(t, "insert into t (k, o, n) values (1, 2, 3)").err)
		is.Equal(t, "1,2,3,null,null,real +Inf,null", strings.Join(o.run(t, "select * from t").rows, " "))
	})

	t.Run("should give the errors of an insert that computes a default in their order: its refusals, the default, NOT NULL, the record, and UNIQUE", func(t *testing.T) {
		// The default of a is a text of 1,200 bytes, which is too long under the limit of 1,000, and that of
		// o overflows.
		long := "hex(hex('" + strings.Repeat("a", 300) + "'))"
		d := newDuo(t, 1000,
			"create table t (k int primary key, n int not null, a text default ("+long+"), c text) strict, without rowid",
			"create table u (k int primary key, n int not null, o int default (9223372036854775807 + 1), c text) strict, without rowid",
			"create table r (k int primary key, n int not null, a text default (hex('"+strings.Repeat("a", 240)+"')), c text) strict, without rowid",
			"insert into t (k, n, a) values (1, 1, 'a')",
			"insert into u (k, n, o) values (1, 1, 1)",
			"insert into r (k, n) values (1, 1)")
		tooLong := strings.Repeat("x", 1001)
		for _, c := range []struct {
			name, src string
			args      []any
			want      string
		}{
			{name: "the number of values before a default that is too long", src: "insert into t (k, n) values (2)", want: "1/1: 1 values for 2 columns"},
			{name: "a column that RETURNING does not find before a default that is too long", src: "insert into t (k, n) values (2, 1) returning zz", want: "1/1: no such column: zz"},
			{name: "a value that is too long before a default that is too long", src: "insert into t (k, n, c) values (2, 1, ?)", args: []any{tooLong}, want: "18/18: string or blob too big"},
			{name: "a default that is too long before NOT NULL, of a column before it", src: "insert into t (k, n) values (2, null)", want: "18/18: string or blob too big"},
			{name: "a default that is too long before NOT NULL of the key", src: "insert into t (n) values (1)", want: "18/18: string or blob too big"},
			{name: "a default that is too long before UNIQUE", src: "insert into t (k, n) values (1, 1)", want: "18/18: string or blob too big"},
			{name: "a default that is too long before DO NOTHING", src: "insert into t (k, n) values (1, 1) on conflict (k) do nothing", want: "18/18: string or blob too big"},
			{name: "a default that is too long before DO UPDATE", src: "insert into t (k, n) values (1, 1) on conflict (k) do update set c = 'c'", want: "18/18: string or blob too big"},
			{name: "a default that is too long without a conflict", src: "insert into t (k, n) values (2, 1) on conflict (k) do update set c = 'c'", want: "18/18: string or blob too big"},
			{name: "NOT NULL where the insert gives the column of the default", src: "insert into t (k, n, a) values (2, null, 'a')", want: "19/1299: NOT NULL constraint failed: t.n"},
			{name: "NOT NULL before the record that a default makes too long", src: "insert into r (k, n, c) values (2, null, ?)", args: []any{strings.Repeat("c", 600)}, want: "19/1299: NOT NULL constraint failed: r.n"},
			{name: "the record that a default makes too long before UNIQUE", src: "insert into r (k, n, c) values (1, 1, ?)", args: []any{strings.Repeat("c", 600)}, want: "18/18: string or blob too big"},
			{name: "UNIQUE after a default that is computed", src: "insert into r (k, n) values (1, 1)", want: "19/1555: UNIQUE constraint failed: r.k"},
		} {
			d.run(c.src, c.args...).is(c.want)
		}
		// s4ql's refusal of a value of another type comes before the default is computed, and its
		// evaluation error of the default before NOT NULL and UNIQUE.
		for _, c := range []struct {
			name, src, err, want string
		}{
			{"the type of a value before a default that is too long", "insert into t (k, n) values (2, 'x')", "not supported",
				"s4ql: not supported: a string literal for the column t.n of type INT"},
			{"the type of a value before a default that overflows", "insert into u (k, n) values (2, 'x')", "not supported",
				"s4ql: not supported: a string literal for the column u.n of type INT"},
			{"the type of a value of DO UPDATE before a default that overflows", "insert into u (k, n) values (2, 1) on conflict (k) do update set c = 1", "not supported", ""},
			{"a default that overflows before NOT NULL", "insert into u (k, n) values (2, null)", evaluationError,
				"s4ql: integer overflow in + in the DEFAULT of the column u.o"},
			{"a default that overflows before UNIQUE", "insert into u (k, n) values (1, 1)", evaluationError,
				"s4ql: integer overflow in + in the DEFAULT of the column u.o"},
			{"a default that overflows before the parts of DO UPDATE", "insert into u (k, n) values (1, 1) on conflict (k) do update set n = 1 / (2 - 2)", evaluationError,
				"s4ql: integer overflow in + in the DEFAULT of the column u.o"},
			{"the parts of DO UPDATE where the insert gives the column of the default", "insert into u (k, n, o) values (1, 1, 1) on conflict (k) do update set n = 1 / (2 - 2)", evaluationError,
				"s4ql: division by zero in / (at offset 75)"},
		} {
			got := d.i.execValues(c.src, nil)
			is.Equal(t, c.err, got.err, c.name)
			if c.want != "" {
				is.Equal(t, c.want, got.message, c.name)
			}
		}
		d.same()
	})

	t.Run("should give attempt to write a readonly database before it computes a default in a read-only transaction", func(t *testing.T) {
		d := newDuo(t, 1000,
			"create table t (k int primary key, a text default (hex(hex('"+strings.Repeat("a", 300)+"'))), o int default (9223372036854775807 + 1)) strict, without rowid")
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		d.o.run(t, "pragma query_only = 1")
		for _, src := range []string{
			"insert into t (k) values (1)",
			"insert into t (k, a) values (1, 'a')",
			"insert into t (k, o) values (1, 1) on conflict (k) do nothing",
			"insert into t (k) values (1) on conflict (k) do update set o = excluded.o",
			"insert into t (k) values (1) returning a",
		} {
			got := d.i.execValues(src, nil)
			is.Equal(t, "8/8: attempt to write a readonly database", got.err, src)
			is.Equal(t, got.err, d.o.run(t, src).err, src)
		}
		is.NotError(t, d.i.c.Commit(t.Context()))
		d.o.run(t, "pragma query_only = 0")
		d.same()
	})

	t.Run("should compute the default of the table as it is in a transaction, also after a roll back, a drop, and a create with another default", func(t *testing.T) {
		d := newDuo(t, 0)
		begin := func() {
			is.NotError(t, d.i.c.Begin(t.Context()))
			is.Equal(t, "", d.o.run(t, "begin").err)
		}
		end := func(commit bool) {
			if commit {
				is.NotError(t, d.i.c.Commit(t.Context()))
				is.Equal(t, "", d.o.run(t, "commit").err)
				return
			}
			is.NotError(t, d.i.c.Rollback(t.Context()))
			is.Equal(t, "", d.o.run(t, "rollback").err)
		}
		begin()
		d.run("create table t (k int primary key, v int default (1 + 1), s text default ('a' || 'b')) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.run("insert into t (v) values (2)").is("19/1299: NOT NULL constraint failed: t.k")
		d.run("insert into t (k, s) values (3, null)").ok()
		end(true)
		begin()
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int default (2 * 3), w text not null default (lower('W'))) strict, without rowid").ok()
		d.run("insert into t (k) values (4)").ok()
		d.run("select * from t").ok()
		end(false)
		d.run("insert into t (k) values (5)").ok()
		begin()
		d.run("drop table t").ok()
		d.run("create table t (k int primary key, v int default (3 - 4)) strict, without rowid").ok()
		d.run("insert into t (k) values (6)").ok()
		end(true)
		want := d.same()
		is.Equal(t, "t (k INT, v INT NULL DEFAULT (3 - 4)): 6,-1\n", want)
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
		d.run("insert into t (k) values (7)").ok()
		d.same()
	})

	t.Run("should do nothing for a create table if not exists with a default that is an expression when the table exists, and keep it out of the log", func(t *testing.T) {
		d := newDuo(t, 0, "create table if not exists t (k int primary key, v int default (1 + 1)) strict, without rowid")
		d.run("create table if not exists t (k int primary key, v int default (2 + 2), w text not null default ('x' || 'y')) strict, without rowid").ok()
		d.run("create table if not exists T (k int primary key default (5 * 5)) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.run("drop table t").ok()
		d.run("create table if not exists t (k int primary key, v text default (lower('V'))) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		want := d.same()
		is.Equal(t, `t (k INT, v TEXT NULL DEFAULT lower("V")): 1,"v"`+"\n", want)
		is.Equal(t, fmt.Sprint([][]string{
			{"create table if not exists t (k int primary key, v int default (1 + 1)) strict, without rowid"},
			{"insert into t (k) values (1)"},
			{"drop table t"},
			{"create table if not exists t (k int primary key, v text default (lower('V'))) strict, without rowid"},
			{"insert into t (k) values (1)"},
		}), fmt.Sprint(logAnnotations(t, d.i.store)))
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
	})

	t.Run("should refuse as not supported a table that SQLite takes under the length limit and whose statement in the cache, which holds the tree of a default, is longer than the limit", func(t *testing.T) {
		// The cache holds the tree as the hexadecimal digits of its bytes, which is longer than the text.
		src := "create table t (k int primary key, v text default (" + strings.Repeat("'a' || ", 60) + "'a')) strict, without rowid"
		d := newDuo(t, 1000)
		is.Equal(t, "", d.o.run(t, src).err, "SQLite takes the table")
		is.Equal(t, "", d.o.run(t, "drop table t").err)
		is.Equal(t, "s4ql: not supported: the table t, whose statement in the cache is longer than the length limit", refused(t, d, src))
		d.run("create table t (k int primary key, v text default ('a' || 'a')) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		d.same()
	})

	t.Run("should check a create table with defaults that are expressions and an insert at once, without the database", func(t *testing.T) {
		for _, src := range []string{everyExpression, "insert into t (k) values (?)"} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.NotError(t, engine.Check(src, s.Parameters()), src)
		}
		// A default that is not constant is SQLite's error of the database, which the check does not give.
		is.NotError(t, engine.Check("create table t (k int primary key, v int default (k)) strict, without rowid", 0))
		is.NotError(t, engine.Check("create table t (k int primary key, v int default (?)) strict, without rowid", 1))
		is.True(t, errors.Is(engine.Check("create table t (k int primary key, v int default (?)) strict, without rowid", 0), engine.ErrArguments))
		err := engine.Check("create table t (k int primary key, v real default (1 + 1)) strict, without rowid", 0)
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		is.Equal(t, "s4ql: not supported: DEFAULT of another type than its column (at offset 50)", err.Error())
	})
}

// excusedDefault is an insert that leaves out a column whose default is an expression that fails
// when it is computed, which SQLite computes to a real, NULL, or an infinity, and the engine's
// refusal of a value of another type than its column that comes before a default is computed and
// before SQLite's `NOT NULL constraint failed`, as [pair.checkDefault] judges them.
const excusedDefault = "insert that computes a default, checked against s4ql's rule"

// checkDefault judges the call c of the insert s, with the arguments args as SQLite binds them, whose
// answer of the engine is got, by s4ql's rule of an insert that computes a default: an insert that
// leaves out a column whose default is an expression, by the table of SQLite.
//
//   - Its refusals come before anything is computed: "not supported" for a value of another type than
//     its column, as [stmttest.ComputedTypeRule] gives it, also where the row gives NULL to a column
//     that does not take it. An upsert with DO UPDATE that has a refusal, of its row or of a part, as
//     [stmttest.UpsertRefusals] gives them, is left to [pair.checkUpsert], which has their order, and
//     must give no error of a default.
//   - Then each such default is computed, in the order of the table. The first operator or call that
//     fails, in the order in which the evaluator computes it, as [stmttest.DefaultFailure] finds it
//     from SQLite's results, decides the call: the engine must give SQLite's `string or blob too big`
//     for a text that is too long, which SQLite gives too, before `NOT NULL constraint failed`, the
//     key, and DO UPDATE, so the statement is run in SQLite for it; and for every other failure the
//     evaluation error of that kind and operator, naming that column, whatever the parts of DO UPDATE
//     and whatever SQLite does, which stores a real, NULL, or an infinity, or fails with an error of
//     their type. SQLite's own value of the text of the default must justify it, as
//     [stmttest.JustifyDefault] says: SQLite reads the text as the pass does, and computes it to a
//     value that s4ql refuses.
//   - Where no default fails, the engine must give no error of a default, and every other rule of
//     the pair judges the call.
//
// In a read-only transaction nothing is computed, and where SQLite does not prepare the statement,
// its error comes first. Where SQLite refuses a query of the walk of a default, the rule decides
// nothing after the refusals. It gives [excusedDefault] if the rule decides the call, or "", and what
// differs from the rule, or "".
func (p *pair) checkDefault(c stmttest.Call, s *stmt.Insert, args []any, got answer) (excuse, failure string) {
	t, o := p.t, p.o
	t.Helper()
	none := func() (string, string) {
		if got.dflt != nil {
			return excusedDefault, fmt.Sprintf("%q with the arguments %#v: the engine gives %q, and the rules compute no default that fails", c.Src, args, got.message)
		}
		return "", ""
	}
	if p.readOnly || len(args) != s.Parameters() || o.prepare(t, c.Src) != nil || p.leafTooLong(s, args) {
		return none()
	}
	table, columns := o.columns(t, s.Table.Value)
	refused := false
	computes, column, due, err := stmttest.DefaultFailure(columns, s, o.limit, p.walkQuery(&refused))
	if err != nil && !refused {
		t.Fatalf("the defaults of the table %v for %q: %v", table, c.Src, err)
	}
	if !computes {
		return none()
	}
	if s.Conflict.Action == stmt.DoUpdate && len(stmttest.UpsertRefusals(table, columns, s, args, false)) > 0 {
		return none()
	}
	if rule := stmttest.ComputedTypeRule(table, columns, s, args); rule != "" {
		if got.err != "not supported" || got.message != rule {
			return excusedDefault, fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%q), and the rule of an insert that computes a default refuses it first with %q", c.Src, args, got, got.message, rule)
		}
		return excusedDefault, ""
	}
	if err != nil {
		// SQLite refuses a query of the walk, so the rule does not say whether a default fails.
		p.count(writeOrderRefused)
		return "", ""
	}
	switch {
	case due == nil:
		return none()
	case due.Kind == expr.ErrTooLong:
		want := o.run(t, c.Src, args...)
		changes, _ := o.changes(t)
		p.prev = changes
		if got.err != tooBig || want.err != tooBig || changes != p.i.changes {
			return excusedDefault, fmt.Sprintf("%q with the arguments %#v: the default of the column %v.%v is too long, and the engine gives %v (changes %v), and SQLite %v (changes %v)", c.Src, args, table, column, got, p.i.changes, want, changes)
		}
		return excusedDefault, ""
	}
	// The failure is SQLite's: it reads the text of the default as the pass does, and computes it to a
	// value that s4ql refuses.
	at := slices.IndexFunc(columns, func(c stmttest.TableColumn) bool { return c.Name == column })
	e, _ := stmttest.DefaultExpression(columns[at].Type, columns[at].Default)
	why, err := stmttest.JustifyDefault(columns[at], e, *due, p.walkQuery(nil))
	switch {
	case err != nil:
		p.count(writeOrderRefused)
		return "", ""
	case why != "":
		return excusedDefault, fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%q), and %v", c.Src, args, got, got.message, why)
	}
	if got.dflt == nil || got.dflt.Table != table || got.dflt.Column != column || got.dflt.Err.Kind != due.Kind || got.dflt.Err.Op.String() != due.Op.String() || got.dflt.Error() != stmttest.DefaultMessage(table, column, *due) {
		return excusedDefault, fmt.Sprintf("%q with the arguments %#v: the engine gives %v (%q), and by the rules the default of the column %v.%v fails first: %v in %v", c.Src, args, got, got.message, table, column, due.Kind, due.Op)
	}
	return excusedDefault, ""
}

// TestPair_defaults pins the rule of [pair.checkDefault]: what it decides, with what the engine
// gives today, and that it fails for an answer that the rule does not allow.
func TestPair_defaults(t *testing.T) {
	long := "hex(hex('" + strings.Repeat("a", 300) + "'))"
	setUp := []string{
		"create table d (k int primary key, s text default ('a' || lower('B')), n int not null, c text) strict, without rowid",
		"create table o (k int primary key, a int default (9223372036854775807 + 1), z int not null default (1 / (2 - 2)), n int not null, c text) strict, without rowid",
		"create table l (k int primary key, a text default (" + long + "), n int not null, c text) strict, without rowid",
		// The smallest integer, which no evaluation error of the default may give, whatever the pass
		// reads.
		"create table s (k int primary key, v int default (-9223372036854775807 - 1), n int not null) strict, without rowid",
		"insert into d (k, n) values (1, 1)",
		"insert into l (k, a, n) values (1, 'a', 1)",
	}
	newSetUp := func(t *testing.T) (*pair, tally) {
		t.Helper()
		y := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), y)
		for _, src := range setUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		return p, y
	}

	t.Run("should decide an insert whose default fails, by the first default in the order of the table and its first operator, and one that s4ql refuses before it computes", func(t *testing.T) {
		p, y := newSetUp(t)
		for n, c := range []struct {
			src     string
			args    []any
			message string
		}{
			{src: "insert into o (k, n) values (1, 1)", message: "s4ql: integer overflow in + in the DEFAULT of the column o.a"},
			{src: "insert into o (k, n, a) values (1, 1, 2)", message: "s4ql: division by zero in / in the DEFAULT of the column o.z"},
			{src: "insert into o (k, n) values (1, null) returning *", message: "s4ql: integer overflow in + in the DEFAULT of the column o.a"},
			{src: "insert into o (k, n) values (1, 1) on conflict (k) do nothing", message: "s4ql: integer overflow in + in the DEFAULT of the column o.a"},
			{src: "insert into o (k, n) values (1, 1) on conflict (k) do update set n = 1 / (3 - 3)", message: "s4ql: integer overflow in + in the DEFAULT of the column o.a"},
			{src: "insert into o (k, n) values (1, ?)", args: []any{"x"}, message: "s4ql: not supported: argument 1, which is text, for the column o.n of type INT"},
			{src: "insert into d (k, n, c) values (2, null, 3)", message: "s4ql: not supported: an integer literal for the column d.c of type TEXT"},
			{src: "insert into d (k, n, c) values (2, null, 3) on conflict (k) do nothing", message: "s4ql: not supported: an integer literal for the column d.c of type TEXT"},
			{src: "insert into l (k, n) values (2, null)", message: ""},
			{src: "insert into l (k, n) values (1, 1) on conflict (k) do update set n = 1 / (3 - 3)", message: ""},
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: c.src, Args: c.args, Supported: true}), c.src)
			is.Equal(t, n+1, y["excused: "+excusedDefault], c.src)
			if c.message == "" {
				is.Equal(t, tooBig, p.last.err, c.src)
				continue
			}
			is.Equal(t, c.message, p.last.message, c.src)
		}
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should decide nothing where no default fails, where the insert gives the column, in a read-only transaction, and where SQLite's error of the statement comes first", func(t *testing.T) {
		p, y := newSetUp(t)
		for _, c := range []stmttest.Call{
			{Src: "insert into d (k, n) values (2, 2)"},
			{Src: "insert into d (k, n) values (3, null)"},
			{Src: "insert into d (k, n) values (1, 1) on conflict (k) do update set c = excluded.s"},
			{Src: "insert into o (k, a, z, n) values (1, 2, 3, 4)"},
			{Src: "insert into o (k, a, z, n) values (2, 2, 3, 'x')"},
			{Src: "insert into o (k, n) values (3, 1) returning nosuch"},
			{Src: "insert into o (k, n, nosuch) values (3, 1, 2)"},
			{Src: "insert into l (k, a, n) values (2, 'a', null)"},
			{Src: "insert into s (k) values (1)"},
			{Src: "insert into s (k, n) values (1, 1) returning v"},
			// An upsert with DO UPDATE gives the refusals of its parts and of its row in an order of its own,
			// before a default is computed.
			{Src: "insert into d (k, n, c) values (4, 1, 3) on conflict (k) do update set n = 'x'"},
			{Src: "insert into d (k, n, c) values (4, 1, 3) on conflict (k) do update set n = 1 where c = 5"},
			{Src: "insert into d (k, n, c) values (4, null, 3) on conflict (k) do update set n = 'x'"},
			{Src: "insert into o (k, n, c) values (4, 1, 3) on conflict (k) do update set n = 'x'"},
			{Src: "insert into o (k, n) values (4, 1) on conflict (k) do update set n = 'x'"},
		} {
			c.Supported = true
			is.Equal(t, "", p.step(c), c.Src)
		}
		p.beginTx(true)
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into o (k, n) values (5, 1)", Supported: true}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into l (k, n) values (5, 1)", Supported: true}))
		p.endTx(true)
		is.Equal(t, 0, y["excused: "+excusedDefault])
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should read a default that ends in a comment, as SQLite keeps it, and decide nothing of a default whose walk SQLite refuses", func(t *testing.T) {
		y := tally{}
		p := newPair(t, newInstance(t, engine.Options{}), y)
		// 200 ones in four sums, each no deeper than a default may be.
		fifty := "(" + strings.TrimSuffix(strings.Repeat("1 + ", 50), " + ") + ")"
		ones := strings.TrimSuffix(strings.Repeat(fifty+" + ", 4), " + ")
		for _, src := range []string{
			"create table m (k int primary key, v int default (9223372036854775807 + 1 -- c\n), s text default ('a' || 'b' /* c */ -- d\n)) strict, without rowid",
			"create table w (k int primary key, v int default (" + ones + ")) strict, without rowid",
			"insert into w (k) values (1)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		is.Equal(t, 0, y["excused: "+excusedDefault])
		is.Equal(t, 1, y["reached: "+writeOrderRefused])
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into m (k) values (1)", Supported: true}))
		is.Equal(t, "s4ql: integer overflow in + in the DEFAULT of the column m.v", p.last.message)
		is.Equal(t, 1, y["excused: "+excusedDefault])
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into m (k, v) values (1, 2)", Supported: true}))
		is.Equal(t, p.o.state(t), p.i.state())
		is.True(t, strings.Contains(p.i.state(), `DEFAULT ("a" || "b")`), p.i.state())
		is.True(t, strings.Contains(p.i.state(), "1,2,\"ab\""), p.i.state())
	})

	t.Run("should fail for an answer that the rule does not allow", func(t *testing.T) {
		p, _ := newSetUp(t)
		s := func(src string) *stmt.Insert {
			t.Helper()
			s, err := stmt.Check(src)
			is.NotError(t, err)
			return s.(*stmt.Insert)
		}
		overflow := &engine.DefaultError{Table: "o", Column: "a", Err: &expr.Error{Kind: expr.ErrOverflow, Op: stmt.ExprAdd}}
		for _, c := range []struct {
			name, src string
			got       answer
		}{
			{"no error where a default fails", "insert into o (k, n) values (1, 1)", answer{}},
			{"SQLite's error where a default fails", "insert into o (k, n) values (1, null)", answer{err: "19/1299: NOT NULL constraint failed: o.n"}},
			{"the error of a later default", "insert into o (k, n) values (1, 1)",
				answer{err: evaluationError, dflt: &engine.DefaultError{Table: "o", Column: "z", Err: &expr.Error{Kind: expr.ErrDivisionByZero, Op: stmt.ExprDivide}}}},
			{"another kind of error of the default", "insert into o (k, n) values (1, 1)",
				answer{err: evaluationError, dflt: &engine.DefaultError{Table: "o", Column: "a", Err: &expr.Error{Kind: expr.ErrNotFinite, Op: stmt.ExprAdd}}}},
			{"another operator of the default", "insert into o (k, n) values (1, 1)",
				answer{err: evaluationError, dflt: &engine.DefaultError{Table: "o", Column: "a", Err: &expr.Error{Kind: expr.ErrOverflow, Op: stmt.ExprSubtract}}}},
			{"the error of a part of DO UPDATE where a default fails", "insert into o (k, n) values (1, 1) on conflict (k) do update set n = 1 / (3 - 3)",
				answer{err: evaluationError, eval: &expr.Error{Kind: expr.ErrDivisionByZero, Op: stmt.ExprDivide, Span: stmt.Span{Start: 67}}}},
			{"the error of a default where the insert gives its column", "insert into o (k, a, z, n) values (1, 2, 3, 4)", answer{err: evaluationError, dflt: overflow}},
			{"the error of a default where none fails", "insert into d (k, n) values (2, 2)", answer{err: evaluationError, dflt: overflow}},
			{"the error of a default where a refusal comes first", "insert into o (k, n) values (1, 'x')", answer{err: evaluationError, dflt: overflow}},
			{"NOT NULL where a refusal comes first", "insert into d (k, n, c) values (2, null, 3)", answer{err: "19/1299: NOT NULL constraint failed: d.n"}},
			{"NOT NULL where a default is too long", "insert into l (k, n) values (2, null)", answer{err: "19/1299: NOT NULL constraint failed: l.n"}},
			{"no error where a default is too long", "insert into l (k, n) values (2, 1)", answer{}},
		} {
			_, failure := p.checkDefault(stmttest.Call{Src: c.src}, s(c.src), nil, c.got)
			is.True(t, failure != "", c.name)
		}
	})
}
