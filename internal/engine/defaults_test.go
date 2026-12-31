package engine_test

import (
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite/clockvfs"
	"maragu.dev/s4ql/internal/sqlite/fixedrandom"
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
	first := strings.ToLower(strings.TrimSpace(src))
	query := strings.HasPrefix(first, "select") || strings.HasPrefix(first, "with")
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
	"r real default .5, z real not null default 0.0, s text default 'it''s', b blob default X'aBcD', e text not null default '', " +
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
		d.run("select * from t order by k").ok()
		d.run("select z, k from t where z = 0.0 and r = 0.5 order by k").ok()
		d.run("select k from t where s = 'it''s' and b = x'abcd' and i = -7 order by k").ok()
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
			"create table u (k real default 0.0 primary key, v int) strict, without rowid")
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
		d.run("select * from t where i is null order by k").ok()
		d.run("insert into t (k, m) values (2, 0)").ok()
		d.run("delete from t where k = 2").ok()
		d.run("select * from t order by k").ok()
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
		d.run("select * from t order by k").ok()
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
	// without the defaults of id, created, updated, and timeout, which are expressions,
	// `('m_' || lower(hex(randomblob(16))))` and `(strftime('%Y-%m-%dT%H:%M:%fZ'))`, so that the inserts
	// give those columns, as an application may; [goqiteFull] has them. goqite's table is STRICT only,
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
		d.run("select id, received, priority from goqite where queue = ? and timeout <= ? and received < ? order by id", "jobs", now, int64(3)).ok()
		d.run("update goqite set timeout = ?, received = ? where queue = ? and id = ?", "2026-11-21T12:00:30.000Z", int64(1), "jobs", "m_1").ok()
		d.run("delete from goqite where queue = ? and id = ?", "jobs", "m_2").ok()
		d.run("insert into goqite (id, created, updated, queue, body, timeout) values ('m_4', ?, ?, 'jobs', x'', ?)", now, now, now).ok()
		want := d.same()
		is.True(t, strings.Contains(want, "received INTEGER DEFAULT 0, priority INTEGER DEFAULT 0"), want)
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state(), "after a replay of the log")
		d.run(send, "m_5", now, now, "jobs", []byte("e"), now, int64(1)).ok()
		d.run("select id, received, priority from goqite order by id").ok()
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
		d.run("select id, received, priority from goqite order by id").ok()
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
		d.run("select * from t order by k").ok()
		d.run("select k from t where i = 3 and g = -12 and j = 3 and h = -2 and r = 3.0 and z = 0.5 and q = 0.5 order by k").ok()
		d.run("select k from t where s = 'ab' and l = 'abc' and x = '00FF' and m = 'm_00ff' and p = 'abc' order by k").ok()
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

	t.Run("should store the 0.0 that a default computes, and fail where one computes -0.0", func(t *testing.T) {
		d := newDuo(t, 0, "create table z (k int primary key, r real default (0.0 * -1.0), q real not null default (-(0.0 * 1))) strict, without rowid")
		d.run("insert into z (k) values (1) returning r, q").is("s4ql: negative zero for the REAL column z.r")
		computed := both(t, d, "insert into z (k, r) values (1, 1.5) returning r, q")
		is.Equal(t, "real 1.5,real 0", strings.Join(computed.rows, " "))
		d.run("insert into z (k, r, q) values (2, 0.0, ?) returning r, q", math.Copysign(0, -1)).is("s4ql: negative zero for the REAL column z.q")
		d.run("select k from z where q = -0.0 order by k").ok()
		is.Equal(t, "z (k INT, r REAL NULL DEFAULT (real 0 * real -1), q REAL DEFAULT -((real 0 * 1))): 1,real 1.5,real 0\n", d.same())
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

	t.Run("should take a default as deep as SQLite allows, compute it after a replay and a restart, and refuse one that is a node deeper, which SQLite refuses", func(t *testing.T) {
		// A sum of n ones is n nodes deep, and a concatenation of n texts under a call is n + 1, as
		// SQLite counts them.
		ones := func(n int) string { return strings.TrimSuffix(strings.Repeat("1 + ", n), " + ") }
		texts := func(n int) string { return "lower(" + strings.TrimSuffix(strings.Repeat("'A' || ", n), " || ") + ")" }
		d := newDuo(t, 0)
		d.run("create table t (k int primary key, v int default (" + ones(stmt.MaxDefaultDepth) + "), s text default (" + texts(stmt.MaxDefaultDepth-1) + ")) strict, without rowid").ok()
		d.run("insert into t (k) values (1)").ok()
		for key, empty := range map[int64]bool{2: true, 3: false} {
			d.i.restart(empty, engine.Options{})
			d.run("insert into t (k) values (?)", key).ok()
		}
		row := `,1000,"` + strings.Repeat("a", 999) + `"`
		is.True(t, strings.HasSuffix(d.same(), "): 1"+row+" 2"+row+" 3"+row+"\n"), "the rows of the table")
		for _, c := range []struct {
			src string
			at  func(src string) int
		}{
			{"create table u (k int primary key, v int default (" + ones(stmt.MaxDefaultDepth+1) + ")) strict, without rowid", func(src string) int { return strings.LastIndex(src, "+") }},
			{"create table u (k int primary key, v text default (" + texts(stmt.MaxDefaultDepth) + ")) strict, without rowid", func(src string) int { return strings.LastIndex(src, "))") }},
		} {
			_, err := d.i.c.Exec(t.Context(), c.src)
			is.Equal(t, "s4ql: not supported: expression deeper than SQLite's limit (at offset "+fmt.Sprint(c.at(c.src))+")", fmt.Sprint(err))
			is.Equal(t, "1/1: Expression tree is too large (maximum depth 1000)", d.o.run(t, c.src).err)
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
			{"create table t (k int primary key, v text default (quote('a'))) strict, without rowid", "function that s4ql does not have (at offset 51)"},
			{"create table t (k int primary key, v text default (strftime('%Y', 'now', 'utc'))) strict, without rowid", "modifier of a date and time function (at offset 73)"},
			{"create table t (k int primary key, v text default (strftime('%Y', '2026-12-04'))) strict, without rowid", "time value other than 'now' (at offset 66)"},
			{"create table t (k int primary key, v blob default (strftime('%Y'))) strict, without rowid", "DEFAULT of another type than its column (at offset 50)"},
			{"create table t (k int primary key, v blob default (randomblob(0))) strict, without rowid", "length of randomblob below 1 (at offset 62)"},
			{"create table t (k int primary key, v blob default (randomblob(2.5))) strict, without rowid", "real as the length of randomblob (at offset 62)"},
			{"create table t (k int primary key, v blob default (randomblob(1 + 1.5))) strict, without rowid", "real as the length of randomblob (at offset 62)"},
			{"create table t (k int primary key, v text default (randomblob(16))) strict, without rowid", "DEFAULT of another type than its column (at offset 50)"},
			{"create table t (k int primary key, v int default (random())) strict, without rowid", "random other than randomblob (at offset 50)"},
			{"create table t (k int primary key, v int default (current_timestamp)) strict, without rowid", "DEFAULT of another type than its column (at offset 49)"},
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
		is.Equal(t, "1,2,3,null,null,real +Inf,null", strings.Join(o.run(t, "select * from t order by k").rows, " "))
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
		d.run("select * from t order by k").ok()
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

	t.Run("should compute strftime and randomblob in a default as SQLite does, at the clock of the insert and with the same stream, in each statement that inserts, and keep the rows after a replay and a restart", func(t *testing.T) {
		d := newDuo(t, 0, goqiteFull,
			"create table v (k int primary key, b blob default (randomblob(4)), h text default (hex(randomblob(2)) || '-' || strftime('%s')), "+
				"y text not null default (strftime(lower('%M-%J'))), j text default (strftime('%J')), n text default (strftime('%Q'))) strict, without rowid")
		goqite := "%Y-%m-%dT%H:%M:%fZ"
		// The tree of each default is in the log, and the table in SQLite has the same.
		is.Equal(t, `q (id TEXT DEFAULT ("m_" || lower(hex(randomblob(16)))), created TEXT DEFAULT strftime("`+goqite+`"), updated TEXT DEFAULT strftime("`+goqite+`"), `+
			`queue TEXT, body BLOB, timeout TEXT DEFAULT strftime("`+goqite+`"), received INTEGER DEFAULT 0, priority INTEGER DEFAULT 0): `+"\n"+
			`v (k INT, b BLOB NULL DEFAULT randomblob(4), h TEXT NULL DEFAULT ((hex(randomblob(2)) || "-") || strftime("%s")), y TEXT DEFAULT strftime(lower("%M-%J")), `+
			`j TEXT NULL DEFAULT strftime("%J"), n TEXT NULL DEFAULT strftime("%Q")): `+"\n", d.same())
		created := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
		d.setClock(created)
		is.Equal(t, `"m_`+strings.ToLower(fixedHex(16))+`","2026-12-04T09:00:00.000Z","2026-12-04T09:00:00.000Z","2026-12-04T09:00:00.000Z"`,
			strings.Join(both(t, d, "insert into q (queue, body) values ('jobs', x'01') returning id, created, updated, timeout").rows, " "))
		// The same stream gives the same id to the second row, which SQLite and s4ql refuse as the key that exists.
		d.run("insert into q (queue, body) values ('jobs', x'02')").is("19/1555: UNIQUE constraint failed: q.id")
		for n, at := range []time.Time{
			time.Date(2026, 12, 4, 9, 0, 1, 500_000_000, time.UTC),
			time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(2024, 2, 29, 23, 59, 59, 999_000_000, time.UTC),
			time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC),
		} {
			d.setClock(at)
			d.run("insert into q (id, queue, body) values (?, 'jobs', x'03')", fmt.Sprint("m_", n)).ok()
			d.run("insert into q (id, queue, body, created) values (?, 'jobs', x'03', 'given')", fmt.Sprint("g_", n)).ok()
			d.run("insert into v (k) values (?)", int64(n)).ok()
			d.run("insert into v (k, b, h) values (?, null, 'given')", int64(10+n)).ok()
			both(t, d, "insert into v (k, y) values (?, 'given') returning *", int64(20+n))
			// An upsert computes the defaults of the row that it proposes, for excluded too, at the time
			// of the statement, as DO UPDATE computes its own strftime.
			both(t, d, "insert into q (id, queue, body) values ('m_0', 'retry', x'04') on conflict (id) do update set updated = excluded.updated, "+
				"timeout = strftime('%Y-%m-%dT%H:%M:%fZ'), queue = excluded.queue || excluded.created returning *")
			both(t, d, "insert into v (k) values (?) on conflict (k) do update set h = excluded.h || excluded.y, b = excluded.b returning *", int64(n))
			d.run("insert into v (k) values (?) on conflict (k) do nothing", int64(n)).ok()
		}
		d.run("select * from q where updated = timeout order by id").ok()
		want := d.same()
		for _, empty := range []bool{true, false} {
			// The rows of the log hold the values that the inserts computed, so that a replay computes
			// nothing, at another time too.
			d.i.clock.set(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
			d.i.restart(empty, engine.Options{})
			is.Equal(t, want, d.i.state(), fmt.Sprint("after a restart, with an empty cache: ", empty))
		}
		// After the restart, the instance computes a later default from its tree, with its own clock and
		// its own stream, as a second instance that replays the log does.
		later := time.Date(2031, 6, 7, 8, 9, 10, 11_000_000, time.UTC)
		d.setClock(later)
		drawn, _ := d.i.random.drawn()
		is.Equal(t, `"m_9","2031-06-07T08:09:10.011Z","2031-06-07T08:09:10.011Z"`, strings.Join(both(t, d, "insert into q (id, queue, body) values ('m_9', 'jobs', x'05') returning id, created, timeout").rows, " "))
		both(t, d, "insert into v (k) values (100) returning *")
		got, _ := d.i.random.drawn()
		is.Equal(t, drawn+2, got, "the defaults after the restart draw anew")
	})

	t.Run("should store NULL that strftime gives in a column that takes it, and give NOT NULL constraint failed for one that does not, also of an upsert, before UNIQUE", func(t *testing.T) {
		d := newDuo(t, 0, "create table n (k int primary key, a text default (strftime('%Q')), b text not null default ('<' || strftime('%Y %')), "+
			"c text not null default (hex(strftime('%Q'))), e text default (lower(strftime('%E')))) strict, without rowid")
		is.Equal(t, `1,null,"given","",null`, strings.Join(both(t, d, "insert into n (k, b) values (1, 'given') returning *").rows, " "))
		d.run("insert into n (k) values (2)").is("19/1299: NOT NULL constraint failed: n.b")
		d.run("insert into n (k) values (1)").is("19/1299: NOT NULL constraint failed: n.b")
		d.run("insert into n (k) values (1) on conflict (k) do update set a = 'x'").is("19/1299: NOT NULL constraint failed: n.b")
		d.run("insert into n (k, b) values (1, 'x')").is("19/1555: UNIQUE constraint failed: n.k")
		d.run("insert into n (k, b) values (1, 'x') on conflict (k) do update set a = 'was null' where excluded.a is null").ok()
		d.run("select k from n where a is null order by k").ok()
		is.Equal(t, `n (k INT, a TEXT NULL DEFAULT strftime("%Q"), b TEXT DEFAULT ("<" || strftime("%Y %")), c TEXT DEFAULT hex(strftime("%Q")), `+
			`e TEXT NULL DEFAULT lower(strftime("%E"))): 1,"was null","given","",null`+"\n", d.same())
	})

	t.Run("should give s4ql's evaluation error for a time outside the range of strftime and a length of randomblob below 1 or of an overflow, naming the column, and SQLite's string or blob too big for a value that is too long", func(t *testing.T) {
		d := newDuo(t, 1000, goqiteFull,
			"create table r (k int primary key, s text default (strftime('%Y')), z blob default (randomblob(1 - 2)), "+
				"o blob default (randomblob(9223372036854775807 + 1)), l blob default (randomblob(1001)), x text default (hex(randomblob(500))), "+
				"f text default (strftime('"+strings.Repeat("%J", 64)+"')), w int) strict, without rowid",
			"create table n (k int primary key, t text not null default (strftime('%Y', 'now'))) strict, without rowid",
			"create table u (k text primary key default (strftime('%Y')), w int) strict, without rowid")
		drawn, _ := d.i.random.drawn()
		d.setClock(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
		for _, c := range []struct {
			src  string
			kind error
			want string
		}{
			{"insert into q (queue, body) values ('jobs', x'01')", expr.ErrTimeRange, "s4ql: time outside the range of the date and time functions in strftime in the DEFAULT of the column q.created"},
			{"insert into r (k) values (1)", expr.ErrTimeRange, "s4ql: time outside the range of the date and time functions in strftime in the DEFAULT of the column r.s"},
			{"insert into r (k, s) values (1, 'x')", expr.ErrRandomLength, "s4ql: length of randomblob that is NULL or below 1 in randomblob in the DEFAULT of the column r.z"},
			{"insert into r (k, s, z) values (1, 'x', null)", expr.ErrOverflow, "s4ql: integer overflow in + in the DEFAULT of the column r.o"},
			// Where SQLite fails at NOT NULL or UNIQUE, below.
			{"insert into n (k) values (1)", expr.ErrTimeRange, "s4ql: time outside the range of the date and time functions in strftime in the DEFAULT of the column n.t"},
			{"insert into u (w) values (1)", expr.ErrTimeRange, "s4ql: time outside the range of the date and time functions in strftime in the DEFAULT of the column u.k"},
		} {
			got := d.i.execValues(c.src, nil)
			is.Equal(t, evaluationError, got.err, c.src)
			is.True(t, errors.Is(got.eval, c.kind), got.message)
			is.Equal(t, c.want, got.message, c.src)
		}
		got, _ := d.i.random.drawn()
		is.Equal(t, drawn+1, got, "goqite's id draws before its created fails, in the order of the table, and a default that fails draws nothing")
		d.setClock(standing)
		for _, src := range []string{
			"insert into r (k, s, z, o) values (1, 'x', null, null)",
			"insert into r (k, s, z, o, l) values (1, 'x', null, null, null)",
			"insert into r (k, s, z, o, l, x) values (1, 'x', null, null, null, null)",
		} {
			d.run(src).is(tooBig)
		}
		is.Equal(t, drawn+2, func() int { n, _ := d.i.random.drawn(); return n }(), "randomblob(500) draws, and hex of it is too long")
		d.run("insert into r (k, s, z, o, l, x, f) values (1, 'x', null, null, null, null, null)").ok()
		// SQLite computes strftime after 9999, randomblob of a length below 1, and the overflow, which
		// s4ql refuses.
		d.o.setClock(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
		is.Equal(t, "", d.o.run(t, "insert into r (k, z, o, l, x, f) values (2, null, null, null, null, null)").err)
		is.Equal(t, "", d.o.run(t, "insert into r (k, s, o, l, x, f) values (3, 'x', null, null, null, null)").err)
		is.Equal(t, tooBig, d.o.run(t, "insert into r (k, s, z, l, x, f) values (4, 'x', null, null, null, null)").err)
		is.Equal(t, `2,"0000",null 3,"x",1`, strings.Join(d.o.run(t, "select k, s, length(z) from r where k > 1 order by k").rows, " "))
		// SQLite computes strftime with 'now' after 9999 to NULL, and the form without it to 0000, so it
		// fails at NOT NULL and at UNIQUE where s4ql gives its error of the range.
		is.Equal(t, "19/1299: NOT NULL constraint failed: n.t", d.o.run(t, "insert into n (k) values (1)").err)
		is.Equal(t, "", d.o.run(t, "insert into u (w) values (1)").err)
		is.Equal(t, "19/1555: UNIQUE constraint failed: u.k", d.o.run(t, "insert into u (w) values (2)").err)
	})

	t.Run("should compute strftime of a default at the one time of the statement, which every default, every row, DO UPDATE, and RETURNING of the statement see, read once, and the time of each insert, not that of create table", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			i.clock.set(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			is.Equal(t, "", i.exec(goqiteFull).err)
			is.Equal(t, "", i.exec("create table s (k int primary key, f text default (strftime('%f')), g text default (strftime('%f') || strftime('%f'))) strict, without rowid").err)
			i.clock.set(standing)
			// Each read of the clock within a statement gives a millisecond more than the first.
			i.clock.moveWithin()
			reads := i.clock.count()
			a := i.query("insert into q (queue, body) values ('jobs', x'01') returning created, updated, timeout")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, `["\"2026-12-03T12:34:56.789Z\",\"2026-12-03T12:34:56.789Z\",\"2026-12-03T12:34:56.789Z\""]`, fmt.Sprintf("%q", a.rows))
			is.Equal(t, 1, i.clock.count()-reads)
			a = i.query("insert into s (k) values (1) returning f, g")
			is.Equal(t, `["\"56.789\",\"56.78956.789\""]`, fmt.Sprintf("%q", a.rows))
			a = i.query("insert into s (k) values (1) on conflict (k) do update set f = excluded.f || '|' || strftime('%f') where excluded.g = strftime('%f') || strftime('%f') returning f")
			is.Equal(t, `["\"56.789|56.789\""]`, fmt.Sprintf("%q", a.rows))
			is.Equal(t, 3, i.clock.count()-reads, "one read for each statement")
			// The rows hold the time of their inserts, and not that of create table, whose %f is 00.000.
			a = i.query("select f, g from s order by k")
			is.Equal(t, `["\"56.789|56.789\",\"56.78956.789\""]`, fmt.Sprintf("%q", a.rows))
			// A statement that computes no default with strftime reads no clock.
			a = i.exec("insert into q (id, created, updated, timeout, queue, body) values ('x', 'a', 'b', 'c', 'jobs', x'02')")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, 3, i.clock.count()-reads)
		}
	})

	t.Run("should draw the bytes of randomblob anew at each computation: for each column, each row, each statement, in a transaction, and for the row that an upsert proposes, and nothing for a statement that is refused", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			is.Equal(t, "", i.exec(goqiteFull).err)
			is.Equal(t, "", i.exec("create table r (k int primary key, a blob default (randomblob(4)), b text default (hex(randomblob(2))), w int) strict, without rowid").err)
			// From now on the bytes of each draw are its number.
			i.random.count()
			drawn := func() int {
				n, _ := i.random.drawn()
				return n
			}
			start := drawn()
			// Draw n of the counting host: its number, little-endian, over length bytes, as hex writes them.
			bytes := func(n, length int) string {
				b := make([]byte, length)
				for j := range b {
					b[j] = byte(uint64(start+n) >> (8 * (j % 8)))
				}
				return fmt.Sprintf("%X", b)
			}
			// blob of draw n, as a state writes it.
			blob := func(n, length int) string {
				return "x'" + strings.ToLower(bytes(n, length)) + "'"
			}
			// Two columns of one row draw twice, in the order of the table.
			a := i.query("insert into r (k) values (1) returning a, b")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, fmt.Sprintf("[%q]", blob(1, 4)+`,"`+bytes(2, 2)+`"`), fmt.Sprintf("%q", a.rows))
			is.Equal(t, start+2, drawn())
			// The same statement again draws again.
			for k := range int64(2) {
				a = i.exec("insert into r (k) values (?)", k+2)
				is.Equal(t, "", a.err, a.message)
			}
			is.Equal(t, start+6, drawn())
			// In a transaction.
			is.NotError(t, i.c.Begin(t.Context()))
			for k := range int64(2) {
				a = i.exec("insert into r (k, b) values (?, 'given')", k+4)
				is.Equal(t, "", a.err, a.message)
			}
			is.NotError(t, i.c.Commit(t.Context()))
			is.Equal(t, start+8, drawn())
			a = i.query("select k, a, b from r order by k")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, fmt.Sprintf(`[%q %q %q %q %q]`,
				`1,`+blob(1, 4)+`,"`+bytes(2, 2)+`"`, `2,`+blob(3, 4)+`,"`+bytes(4, 2)+`"`, `3,`+blob(5, 4)+`,"`+bytes(6, 2)+`"`,
				`4,`+blob(7, 4)+`,"given"`, `5,`+blob(8, 4)+`,"given"`), fmt.Sprintf("%q", a.rows))
			// An upsert draws for the row that it proposes, whether or not a row has the key, and DO
			// UPDATE reads those bytes in excluded.
			a = i.query("insert into r (k) values (1) on conflict (k) do update set a = excluded.a, b = excluded.b returning a, b")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, fmt.Sprintf("[%q]", blob(9, 4)+`,"`+bytes(10, 2)+`"`), fmt.Sprintf("%q", a.rows))
			a = i.exec("insert into r (k) values (1) on conflict (k) do nothing")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, start+12, drawn())
			// UNIQUE comes after the defaults, so a key that exists draws too, and stores nothing.
			a = i.exec("insert into r (k) values (1)")
			is.Equal(t, "19/1555: UNIQUE constraint failed: r.k", a.err)
			is.Equal(t, start+14, drawn())
			// goqite's id draws 16 bytes for each message.
			a = i.query("insert into q (queue, body) values ('jobs', x'01') returning id")
			is.Equal(t, fmt.Sprintf("[%q]", `"m_`+strings.ToLower(bytes(15, 16))+`"`), fmt.Sprintf("%q", a.rows))
			a = i.query("insert into q (queue, body) values ('jobs', x'02') returning id")
			is.Equal(t, fmt.Sprintf("[%q]", `"m_`+strings.ToLower(bytes(16, 16))+`"`), fmt.Sprintf("%q", a.rows))
			is.Equal(t, start+16, drawn())
			// A statement that is refused, or fails before its row is built, draws nothing.
			for _, c := range []struct{ src, err string }{
				{"insert into r (k, nosuch) values (9, 1)", "1/1: table r has no column named nosuch"},
				{"insert into r (k, w) values (9, 'text')", "not supported"},
				{"insert into r (k, a) values (9, 1.5)", "not supported"},
				{"insert into r (k, a) values (9, 1.5) returning 1 + 1", "not supported"},
				{"insert into r (k, a) values (9, 1), (10, 1.5) on conflict (k) do nothing returning 1 + 1", "not supported"},
				{"insert into r (k) values (9) on conflict (nosuch) do nothing", "1/1: no such column: nosuch"},
				{"insert into r (k) values (9, 10)", "1/1: 2 values for 1 columns"},
			} {
				a = i.exec(c.src)
				is.Equal(t, c.err, a.err, c.src)
			}
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			a = i.exec("insert into r (k) values (9)")
			is.Equal(t, "8/8: attempt to write a readonly database", a.err)
			is.NotError(t, i.c.Commit(t.Context()))
			is.Equal(t, start+16, drawn())
		}
	})

	t.Run("should draw for the row of an insert that fails at NOT NULL or UNIQUE or in DO UPDATE, and nothing for an upsert in a read-only transaction or whose DO UPDATE is refused for a type", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			is.Equal(t, "", i.exec("create table r (k int primary key, a blob default (randomblob(4)), m text not null default (strftime('%Q')), "+
				"w int, b text default (hex(randomblob(2)) || strftime('%s'))) strict, without rowid").err)
			is.Equal(t, "", i.exec("create table s (k int primary key, a blob default (randomblob(4)), m text not null, w int) strict, without rowid").err)
			i.random.count()
			drawn := func() int {
				n, _ := i.random.drawn()
				return n
			}
			for _, c := range []struct {
				src, err string
				draws    int
			}{
				// NOT NULL of a default that strftime makes NULL comes after both draws of the row.
				{"insert into r (k) values (1)", "19/1299: NOT NULL constraint failed: r.m", 2},
				// NOT NULL of a value that the statement gives NULL comes after the draws too.
				{"insert into s (k, m) values (1, null)", "19/1299: NOT NULL constraint failed: s.m", 1},
				{"insert into r (k, m) values (1, null)", "19/1299: NOT NULL constraint failed: r.m", 2},
				{"insert into r (k, m) values (1, 'x')", "", 2},
				// UNIQUE comes after the draws.
				{"insert into r (k, m) values (1, 'y')", "19/1555: UNIQUE constraint failed: r.k", 2},
				// Given values, also NULL, draw nothing for their columns.
				{"insert into r (k, m, a, b) values (2, 'x', null, null)", "", 0},
				{"insert into r (k, m, a, b) values (3, 'x', x'00', 'b')", "", 0},
				// A refusal of the type of a value of DO UPDATE comes before the defaults of the proposed row.
				{"insert into r (k, m, w) values (1, 'x', 'text') on conflict (k) do update set w = 1", "not supported", 0},
				{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 'text'", "not supported", 0},
				{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 1 where w = 'text'", "not supported", 0},
				{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 1", "", 2},
				// A part of DO UPDATE that fails comes after the draws.
				{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 1 / (3 - 3)", "evaluation error", 2},
				// DO NOTHING on a conflict draws.
				{"insert into r (k, m) values (1, 'x') on conflict (k) do nothing", "", 2},
			} {
				before := drawn()
				a := i.exec(c.src)
				is.Equal(t, c.err, a.err, c.src+" "+a.message)
				is.Equal(t, c.draws, drawn()-before, "draws of "+c.src)
			}
			// In a read-only transaction an upsert draws nothing, with DO UPDATE and with DO NOTHING.
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			before := drawn()
			a := i.exec("insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 2")
			is.Equal(t, "8/8: attempt to write a readonly database", a.err)
			a = i.exec("insert into r (k, m) values (9, 'x') on conflict (k) do nothing")
			is.Equal(t, "8/8: attempt to write a readonly database", a.err)
			is.NotError(t, i.c.Commit(t.Context()))
			is.Equal(t, 0, drawn()-before, "draws of upserts in a read-only transaction")
		}
	})

	t.Run("should compute strftime of every default of a row and of DO UPDATE at one instant under a clock that moves at every read", func(t *testing.T) {
		for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
			i.clock.set(time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC))
			i.clock.tick(time.Millisecond)
			is.Equal(t, "", i.exec("create table c (k int primary key, f text default (strftime('%f')), g text default (strftime('%f') || '|' || strftime('%f')), n text) strict, without rowid").err)
			a := i.query("insert into c (k) values (1) returning f, g")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, `["\"05.006\",\"05.006|05.006\""]`, fmt.Sprintf("%q", a.rows))
			a = i.query("insert into c (k) values (1) on conflict (k) do update set n = excluded.f || '|' || excluded.g || '|' || strftime('%f') returning n")
			is.Equal(t, "", a.err, a.message)
			is.Equal(t, `["\"05.007|05.007|05.007|05.007\""]`, fmt.Sprintf("%q", a.rows))
		}
	})
}

// goqiteFull is the create table of goqite v0.4.0's schema_sqlite.sql, with its columns in its order
// and its defaults, those of id, created, updated, and timeout expressions with randomblob and
// strftime, and WITHOUT ROWID, which s4ql needs where goqite's table is STRICT only; named q.
const goqiteFull = "create table q (\n" +
	"  id text primary key default ('m_' || lower(hex(randomblob(16)))),\n" +
	"  created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),\n" +
	"  updated text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),\n" +
	"  queue text not null,\n" +
	"  body blob not null,\n" +
	"  timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),\n" +
	"  received integer not null default 0,\n" +
	"  priority integer not null default 0\n" +
	") strict, without rowid"

// fixedHex of the bytes that [fixedrandom.Fill] gives for a blob of n bytes, as hex writes them.
func fixedHex(n int) string {
	p := make([]byte, n)
	fixedrandom.Fill(p)
	return fmt.Sprintf("%X", p)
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
		p.count("default that is too long, where SQLite gives string or blob too big too")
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
	want := stmttest.DefaultMessage(table, column, *due)
	if got.dflt == nil || got.dflt.Table != table || got.dflt.Column != column || got.dflt.Err.Kind != due.Kind || got.dflt.Err.Op.String() != due.Op.String() || got.dflt.Error() != want {
		difference := ""
		if got.dflt != nil && got.dflt.Error() != want && strings.EqualFold(got.dflt.Error(), want) {
			difference = "different spelling in DEFAULT: "
		}
		return excusedDefault, fmt.Sprintf("%v%q with the arguments %#v: the engine gives %v (%q), and by the rules the default of the column %v.%v fails first: %v in %v", difference, c.Src, args, got, got.message, table, column, due.Kind, due.Op)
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

// vectorsFile holds the recorded meanings of the stored operators and functions of a default, which
// [TestDefault_vectors] computes and [TestDefault_vectorsOfSQLite] writes.
const vectorsFile = "testdata/default-vectors.txt"

// vectorsLineBound and vectorsFileBound are the most bytes of a line of [vectorsFile] and of the
// file, which keep it fit for git and a review: 64 KiB and 4 MiB, when its longest line had 2,071
// bytes and the file 1,023,944.
const vectorsLineBound, vectorsFileBound = 64 << 10, 4 << 20

// vectorsTooLarge says what of the content of [vectorsFile] is too large, by [vectorsLineBound] and
// [vectorsFileBound], the lines first, or "".
func vectorsTooLarge(content string) string {
	for n, l := range strings.Split(content, "\n") {
		if len(l) > vectorsLineBound {
			return fmt.Sprintf("line %v of %v has %v bytes, more than %v: draw its tree smaller, such as a randomblob of a few bytes or under a lowered limit, before the line is written", n+1, vectorsFile, len(l), vectorsLineBound)
		}
	}
	if len(content) > vectorsFileBound {
		return fmt.Sprintf("%v has %v bytes, more than %v: draw new sections with fewer or shorter trees, or raise the bound if the file must grow, since a line is never taken out", vectorsFile, len(content), vectorsFileBound)
	}
	return ""
}

var writeVectors = flag.Bool("vectors", false, "write "+vectorsFile+" again from the sections of TestDefault_vectorsOfSQLite, which only adds lines to it")

// redefineVectors lets -vectors change lines too, after a move of the pinned SQLite that changes the
// answer of an operator or a function.
var redefineVectors = flag.Bool("vectors-redefine", false, "let -vectors change the value of a line, and log each that changes")

// vectorsHeader is the header of [vectorsFile].
const vectorsHeader = `# The meanings of the stored operators and functions of a default, as vectors: trees of the commit
# format, each with the value or the error that it gives. A stored operator or function changes
# its meaning only where a move of the pinned SQLite changes SQLite's answer, so a line of this file
# changes only then, and docs/todo/sqlite-pin.md records the cases. A new value of the enumeration
# Operator or Function adds lines, in a section of its own at the end.
#
# TestDefault_vectorsOfSQLite in internal/engine draws the sections from generators with fixed
# seeds, checks each vector against SQLite 3.55.0, and writes the file with the flag -vectors,
# which it refuses to do where a line before would change, unless -vectors-redefine is given too, for
# a move of the pin. The file is never edited by hand: the test fails where it differs from what the sections draw. TestDefault_vectors computes each tree
# and compares.
#
# A line holds, separated by tabs: the length limit of the computation, the type of the tree, the
# bytes of the tree as format.MarshalExpression gives them, in hexadecimal, and the value (an
# integer, a real as Go's shortest text of it, or text, quoted as Go quotes it) or the error of the
# evaluator, by its kind and its operator or function.
#
# A tree that reads the host, with a call of FUNCTION_STRFTIME or FUNCTION_RANDOMBLOB, has a field
# more before the value: what it reads, separated by spaces, "now=" and the instant of the statement
# as a Julian day number times 86,400,000, for a tree with FUNCTION_STRFTIME, and "random=fixed", the
# bytes of fixedrandom.Fill in internal/sqlite/fixedrandom at each draw, for a tree with
# FUNCTION_RANDOMBLOB. Its value may also be a blob, in hexadecimal, or NULL.
`

// vector of [vectorsFile]: a tree of the type typ, "integer", "real", "text", or "blob", computed
// under the length limit, at the instant now, a Julian day number times 86,400,000, where it calls
// strftime, and with the bytes of [fixedrandom.Fill] where it calls randomblob.
type vector struct {
	limit int
	typ   string
	tree  *s4qlpb.Expression
	now   int64
}

// vectorSection of [vectorsFile]: its name, which is a comment line before its vectors, and its
// vectors. Each section draws from its own generator and seed, so that a section added later
// changes no line of an earlier one.
type vectorSection struct {
	name    string
	vectors func() []vector
}

// vectorSections in the order of [vectorsFile]. A new value of an enumeration adds a section at the
// end, and the sections before never change.
var vectorSections = []vectorSection{
	{name: "OPERATOR_NEGATE to OPERATOR_CONCATENATE (1 to 6), FUNCTION_LOWER and FUNCTION_HEX (1 and 2)", vectors: vectorsOfLowerAndHex},
	{name: "FUNCTION_STRFTIME and FUNCTION_RANDOMBLOB (3 and 4)", vectors: vectorsOfStrftimeAndRandomblob},
	{name: "FUNCTION_DATE to FUNCTION_JULIANDAY (5 to 9), which read now= as FUNCTION_STRFTIME does", vectors: vectorsOfCurrentTime},
	{name: "OPERATOR_EQUAL to OPERATOR_CASE_OF (7 to 19) and FUNCTION_COALESCE to FUNCTION_IF (10 to 14)", vectors: vectorsOfChoices},
	{name: "FUNCTION_LENGTH to FUNCTION_MAX (15 to 35)", vectors: vectorsOfFunctions},
}

// The trees of the vectors, written from the numbers of the enumerations.
func vLiteral(v any) *s4qlpb.Expression {
	var value *s4qlpb.Value
	switch v := v.(type) {
	case nil:
		value = s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	case int64:
		value = s4qlpb.Value_builder{Integer: new(v)}.Build()
	case float64:
		value = s4qlpb.Value_builder{Real: new(v)}.Build()
	case string:
		value = s4qlpb.Value_builder{Text: new(v)}.Build()
	case []byte:
		value = s4qlpb.Value_builder{Blob: append([]byte{}, v...)}.Build()
	default:
		panic(fmt.Sprintf("a literal of type %T", v))
	}
	return s4qlpb.Expression_builder{Literal: value}.Build()
}

func vOperation(number int32, operands ...*s4qlpb.Expression) *s4qlpb.Expression {
	return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: new(s4qlpb.Operator(number)), Operands: operands}.Build()}.Build()
}

func vCall(number int32, arguments ...*s4qlpb.Expression) *s4qlpb.Expression {
	return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: new(s4qlpb.Function(number)), Arguments: arguments}.Build()}.Build()
}

const (
	vNegate      = 1
	vAdd         = 2
	vSubtract    = 3
	vMultiply    = 4
	vDivide      = 5
	vConcatenate = 6
	vEqual       = 7
	vNotEqual    = 8
	vLess        = 9
	vLessEqual   = 10
	vGreater     = 11
	vGreaterEq   = 12
	vIsNull      = 13
	vIsNotNull   = 14
	vIn          = 15
	vNotIn       = 16
	vAnd         = 17
	vCase        = 18
	vCaseOf      = 19
	vLower       = 1
	vHex         = 2
	vStrftime    = 3
	vRandomblob  = 4
	vDate        = 5
	vTime        = 6
	vDatetime    = 7
	vUnixepoch   = 8
	vJulianday   = 9
	vCoalesce    = 10
	vIfnull      = 11
	vNullif      = 12
	vIif         = 13
	vIf          = 14
	vLength      = 15
	vUpper       = 16
	vSubstr      = 17
	vSubstring   = 18
	vReplace     = 19
	vTrim        = 20
	vLtrim       = 21
	vRtrim       = 22
	vInstr       = 23
	vAbs         = 24
	vRound       = 25
	vUnicode     = 26
	vChar        = 27
	vTypeof      = 28
	vOctetLength = 29
	vCastInteger = 30
	vCastReal    = 31
	vCastText    = 32
	vCastBlob    = 33
	vMin         = 34
	vMax         = 35
	// vDefaultLimit is SQLite's default length limit, which s4ql takes too.
	vDefaultLimit = 1_000_000_000
)

// vectorsOfLowerAndHex of the first section: every operator on the edges of its operands, in each
// order of a failing operand before another, and lower, hex, and || at, one below, and one above
// lowered length limits; and random trees of them.
func vectorsOfLowerAndHex() []vector {
	var vs []vector
	add := func(limit int, typ string, tree *s4qlpb.Expression) {
		vs = append(vs, vector{limit: limit, typ: typ, tree: tree})
	}
	ints := []int64{math.MinInt64, math.MinInt64 + 1, -4611686018427387904, -3037000500, -2, -1, 0, 1, 2, 3037000499, 3037000500,
		4611686018427387904, math.MaxInt64 - 1, math.MaxInt64}
	someInts := []int64{math.MinInt64, -1, 0, 1, 3037000500, math.MaxInt64}
	reals := []float64{0, math.Copysign(0, -1), 0.5, 1, -1, 0.1, 1.5, 9007199254740992, 9223372036854775808, -9223372036854775808, 1e308,
		math.MaxFloat64, -math.MaxFloat64, math.SmallestNonzeroFloat64, 2.2250738585072014e-308}
	arithmetic := []int32{vAdd, vSubtract, vMultiply, vDivide}

	// Arithmetic on the edges of its operands, at the default limit.
	for _, v := range ints {
		add(vDefaultLimit, "integer", vOperation(vNegate, vLiteral(v)))
	}
	for _, v := range reals {
		add(vDefaultLimit, "real", vOperation(vNegate, vLiteral(v)))
	}
	for _, op := range arithmetic {
		for _, a := range ints {
			for _, b := range ints {
				add(vDefaultLimit, "integer", vOperation(op, vLiteral(a), vLiteral(b)))
			}
		}
		for _, a := range reals {
			for _, b := range reals {
				add(vDefaultLimit, "real", vOperation(op, vLiteral(a), vLiteral(b)))
			}
		}
		for _, a := range someInts {
			for _, b := range reals {
				add(vDefaultLimit, "real", vOperation(op, vLiteral(a), vLiteral(b)))
				add(vDefaultLimit, "real", vOperation(op, vLiteral(b), vLiteral(a)))
			}
		}
	}

	// The order of two operands that fail: the left fails first.
	failing := []struct {
		typ  string
		tree *s4qlpb.Expression
	}{
		{"integer", vOperation(vAdd, vLiteral(int64(math.MaxInt64)), vLiteral(int64(1)))},
		{"integer", vOperation(vSubtract, vLiteral(int64(math.MinInt64)), vLiteral(int64(1)))},
		{"integer", vOperation(vMultiply, vLiteral(int64(math.MinInt64)), vLiteral(int64(-1)))},
		{"integer", vOperation(vDivide, vLiteral(int64(1)), vLiteral(int64(0)))},
		{"integer", vOperation(vNegate, vLiteral(int64(math.MinInt64)))},
		{"real", vOperation(vMultiply, vLiteral(1e308), vLiteral(10.0))},
		{"real", vOperation(vAdd, vLiteral(math.MaxFloat64), vLiteral(math.MaxFloat64))},
		{"real", vOperation(vDivide, vLiteral(1.5), vLiteral(0.0))},
	}
	for _, op := range arithmetic {
		for _, a := range failing {
			for _, b := range failing {
				typ := "integer"
				if a.typ == "real" || b.typ == "real" {
					typ = "real"
				}
				add(vDefaultLimit, typ, vOperation(op, a.tree, b.tree))
			}
			add(vDefaultLimit, a.typ, vOperation(op, a.tree, vLiteral(int64(1))))
			add(vDefaultLimit, a.typ, vOperation(op, vLiteral(int64(1)), a.tree))
		}
	}
	for _, a := range failing {
		add(vDefaultLimit, a.typ, vOperation(vNegate, a.tree))
	}

	// lower, hex, and || at the default limit.
	texts := []string{"", "a", "A", "Az", "AbC", "ÀÉÎ", "àéî", "ß", "ẞ", "İ", "ǅ", "Σσς", "日本語", "😀", "\t\n\r", `'"`, "x'00'",
		"MiXeD 123 @[`{", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "Ω≈ç√"}
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	blobs := [][]byte{{}, {0}, {0xff}, every, {0x7f, 0x80}, {0, 'a', 0}}
	for _, s := range texts {
		add(vDefaultLimit, "text", vCall(vLower, vLiteral(s)))
		add(vDefaultLimit, "text", vCall(vHex, vLiteral(s)))
		add(vDefaultLimit, "text", vCall(vLower, vCall(vHex, vLiteral(s))))
		add(vDefaultLimit, "text", vCall(vHex, vCall(vLower, vLiteral(s))))
	}
	for _, b := range blobs {
		add(vDefaultLimit, "text", vCall(vHex, vLiteral(b)))
		add(vDefaultLimit, "text", vCall(vLower, vCall(vHex, vLiteral(b))))
		add(vDefaultLimit, "text", vOperation(vConcatenate, vLiteral("m_"), vCall(vLower, vCall(vHex, vLiteral(b)))))
	}
	for i, a := range texts {
		for _, b := range texts[i%3:] {
			add(vDefaultLimit, "text", vOperation(vConcatenate, vLiteral(a), vLiteral(b)))
		}
	}

	// lower, hex, and || at, one below, and one above lowered limits: lower fails for a text as long as
	// the limit, hex for one at least half as long, and || for a result longer than the limit; a
	// literal longer than the limit fails before anything is computed.
	for _, limit := range []int{32, 100} {
		text := func(n int) string { return "A" + strings.Repeat("b", n-1) }
		for n := limit - 2; n <= limit+1; n++ {
			add(limit, "text", vCall(vLower, vLiteral(text(n))))
			add(limit, "text", vOperation(vConcatenate, vLiteral(text(n/2)), vLiteral(text(n-n/2))))
			add(limit, "text", vCall(vLower, vOperation(vConcatenate, vLiteral(text(n/2)), vLiteral(text(n-n/2)))))
			add(limit, "text", vOperation(vConcatenate, vLiteral(""), vLiteral(text(n))))
		}
		// Two bytes for each É.
		for n := limit/2 - 1; n <= limit/2+1; n++ {
			add(limit, "text", vCall(vLower, vLiteral(strings.Repeat("É", n))))
		}
		for n := (limit-1)/2 - 1; n <= (limit-1)/2+2; n++ {
			add(limit, "text", vCall(vHex, vLiteral(text(n))))
			add(limit, "text", vCall(vHex, vLiteral(every[:n])))
			add(limit, "text", vCall(vLower, vCall(vHex, vLiteral(every[256-n:]))))
		}
		add(limit, "text", vCall(vHex, vLiteral(every[:limit+1])))
		// Two operands that are too long: the left fails first.
		long, longer := vCall(vLower, vLiteral(text(limit))), vCall(vHex, vLiteral(text(limit)))
		add(limit, "text", vOperation(vConcatenate, long, longer))
		add(limit, "text", vOperation(vConcatenate, longer, long))
		add(limit, "text", vOperation(vConcatenate, vOperation(vConcatenate, vLiteral(text(limit)), vLiteral("a")), long))
	}

	// Random trees of every operator and function on the edges, under the default limit and lowered
	// ones.
	r := rand.New(rand.NewPCG(1, 1))
	var tree func(typ string, depth int) *s4qlpb.Expression
	tree = func(typ string, depth int) *s4qlpb.Expression {
		if depth <= 1 || r.IntN(5) == 0 {
			switch typ {
			case "integer":
				return vLiteral(ints[r.IntN(len(ints))])
			case "real":
				return vLiteral(reals[r.IntN(len(reals))])
			case "blob":
				return vLiteral(blobs[r.IntN(len(blobs))])
			}
			return vLiteral(texts[r.IntN(len(texts))])
		}
		switch typ {
		case "integer":
			if r.IntN(5) == 0 {
				return vOperation(vNegate, tree("integer", depth-1))
			}
			return vOperation(arithmetic[r.IntN(4)], tree("integer", depth-1), tree("integer", depth-1))
		case "real":
			if r.IntN(5) == 0 {
				return vOperation(vNegate, tree("real", depth-1))
			}
			left, right := "real", "real"
			switch r.IntN(4) {
			case 0:
				left = "integer"
			case 1:
				right = "integer"
			}
			return vOperation(arithmetic[r.IntN(4)], tree(left, depth-1), tree(right, depth-1))
		case "blob":
			return vLiteral(blobs[r.IntN(len(blobs))])
		}
		switch r.IntN(4) {
		case 0:
			return vCall(vLower, tree("text", depth-1))
		case 1:
			if r.IntN(2) == 0 {
				return vCall(vHex, tree("blob", depth-1))
			}
			return vCall(vHex, tree("text", depth-1))
		}
		return vOperation(vConcatenate, tree("text", depth-1), tree("text", depth-1))
	}
	for len(vs) < 6000 {
		typ := []string{"integer", "real", "text"}[r.IntN(3)]
		t := tree(typ, 2+r.IntN(4))
		if t.HasLiteral() {
			continue
		}
		add([]int{vDefaultLimit, 32, 100}[r.IntN(3)], typ, t)
	}
	return vs
}

// vInstant of the Julian day number jd times 86,400,000, as SQLite reads it from the clock.
func vInstant(jd int64) time.Time {
	return time.UnixMilli(jd - clockvfs.JulianMillis(time.Unix(0, 0))).UTC()
}

// vJulian of the instant t, a Julian day number times 86,400,000.
func vJulian(t time.Time) int64 {
	return clockvfs.JulianMillis(t)
}

// vectorsOfStrftimeAndRandomblob of the second section: strftime of every specifier, alone and in
// formats of several, at the edges of the calendar and of the range of SQLite's date and time
// functions, a time outside that range, unknown specifiers and a % at the end, formats that ||,
// lower, hex, and strftime make, and texts at, one below, and one above lowered length limits;
// randomblob of lengths at their edges, alone and through hex, lower, and ||, at lowered limits; NULL
// through each function of text; and random trees of every operator and function.
func vectorsOfStrftimeAndRandomblob() []vector {
	var vs []vector
	standing := vJulian(time.Date(2026, 12, 4, 13, 14, 15, 678_000_000, time.UTC))
	add := func(limit int, typ string, now int64, tree *s4qlpb.Expression) {
		vs = append(vs, vector{limit: limit, typ: typ, tree: tree, now: now})
	}
	text := func(s string) *s4qlpb.Expression { return vLiteral(s) }
	integer := func(n int64) *s4qlpb.Expression { return vLiteral(n) }
	strftime := func(format *s4qlpb.Expression) *s4qlpb.Expression { return vCall(vStrftime, format) }
	randomblob := func(n *s4qlpb.Expression) *s4qlpb.Expression { return vCall(vRandomblob, n) }

	// The specifiers of SQLite 3.55.0, alone, each between two bytes that are no specifier, and all
	// of them in one format, at the edges of the calendar: the epoch, leap days, the turns of years,
	// centuries, and the first weeks of a year, hours that %I, %l, and %p turn, milliseconds whose
	// seconds have no exact double, and the first and last instants that SQLite takes.
	const specifiers = "dfFGgHkIljJmMpPRsSTuwUVWYe%"
	var every strings.Builder
	for _, c := range specifiers {
		fmt.Fprintf(&every, "<%%%c>", c)
	}
	formats := []string{every.String(), "%Y-%m-%dT%H:%M:%fZ", "%F %T", "%Y%m%d%H%M%S", "%G-W%V-%u", "%g %U %W %w %j",
		"%e|%k|%l|%I|%p|%P|%R", "", "no specifier", "100%%", "%%%Y%%", "é%dé", "%%Y"}
	for _, c := range specifiers {
		formats = append(formats, "%"+string(c))
	}
	instants := []int64{
		vJulian(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(1900, 2, 28, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(2000, 2, 29, 0, 0, 0, 1_000_000, time.UTC)),
		vJulian(time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2100, 3, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2026, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2020, 12, 31, 12, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2021, 1, 3, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(2021, 1, 4, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2024, 12, 30, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2010, 1, 3, 18, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2026, 6, 1, 0, 0, 1, 5_000_000, time.UTC)),
		vJulian(time.Date(2026, 6, 1, 11, 59, 0, 335_000_000, time.UTC)),
		vJulian(time.Date(2026, 6, 1, 12, 0, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(2026, 6, 1, 23, 0, 0, 1_000_000, time.UTC)),
		vJulian(time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		1, 8_640_000, 8_640_001, 464269060799999,
		standing,
	}
	for _, at := range instants {
		for _, f := range formats {
			add(vDefaultLimit, "text", at, strftime(text(f)))
		}
	}

	// A time outside the range of SQLite's date and time functions, where SQLite gives NULL. The error
	// comes before the specifiers are read, so a format that gives NULL for them fails too. The last is
	// -5000-01-01 00:00 UTC, as a literal, since [vJulian] gives -1 for every instant below the range.
	for _, at := range []int64{0, -1, 464269060800000, -9_085_176_000_000} {
		add(vDefaultLimit, "text", at, strftime(text("%Y")))
		add(vDefaultLimit, "text", at, strftime(text("no specifier")))
		add(vDefaultLimit, "text", at, strftime(text("%Q")))
	}

	// Formats that give NULL, and NULL through each function of text.
	for _, f := range []string{"%Q", "%", "%Y%", "%y", "%E", "%c", "%D", "%Z", "%z", "%n", "%t", "%a", "%A", "%b", "%B", "%h", "%x", "%X", "%C", "%r", "%%%"} {
		add(vDefaultLimit, "text", standing, strftime(text(f)))
	}
	null := strftime(text("%Q"))
	for _, tree := range []*s4qlpb.Expression{
		vCall(vLower, null), vCall(vHex, null), vCall(vLower, vCall(vHex, null)), strftime(null), strftime(vCall(vHex, null)),
		vOperation(vConcatenate, null, text("a")), vOperation(vConcatenate, text("a"), null), vOperation(vConcatenate, null, null),
		vOperation(vConcatenate, text("m_"), vCall(vLower, vCall(vHex, null))),
	} {
		add(vDefaultLimit, "text", standing, tree)
	}

	// Formats that other functions make: lower turns %Y to %y, which is no specifier, and a format of
	// strftime reads the instant twice.
	for _, tree := range []*s4qlpb.Expression{
		strftime(vOperation(vConcatenate, text("%"), text("Y"))),
		strftime(vCall(vLower, text("%Y-%M"))),
		strftime(vCall(vLower, text("%H:%S"))),
		strftime(vOperation(vConcatenate, text("%"), strftime(text("%m")))),
		strftime(strftime(text("%%Y"))),
		strftime(vCall(vHex, text("%"))),
		vOperation(vConcatenate, text("m_"), strftime(text("%s"))),
		vCall(vHex, strftime(text("%Y-%m-%d"))),
		vCall(vLower, strftime(text("%p %P"))),
		vOperation(vConcatenate, strftime(text("%Y")), strftime(text("%j"))),
	} {
		add(vDefaultLimit, "text", standing, tree)
	}

	// strftime at, one below, and one above lowered limits: it fails for a text as long as the limit,
	// counting the byte after it, and for a literal longer than the limit. A %f or a %J near the limit,
	// before which SQLite asks for room for the longest number, is pinned against SQLite where the
	// evaluator's model of it is, in internal/expr.
	for _, limit := range []int{32, 100} {
		for n := limit - 2; n <= limit+1; n++ {
			add(limit, "text", standing, strftime(text("A"+strings.Repeat("b", n-1))))
			// %Y writes 4 bytes for 2 of its format.
			add(limit, "text", standing, strftime(text("%Y"+strings.Repeat("b", n-4))))
			add(limit, "text", standing, strftime(text(strings.Repeat("%%", n/2)+strings.Repeat("c", n%2))))
			add(limit, "text", standing, vOperation(vConcatenate, strftime(text("%Y")), text(strings.Repeat("d", n-4))))
		}
	}

	// randomblob of lengths at their edges, alone and through hex, lower, and ||.
	for _, n := range []int64{1, 2, 7, 8, 9, 16, 255, 256, 1000, 0, -1, -16, math.MinInt64, math.MaxInt64} {
		add(vDefaultLimit, "blob", 0, randomblob(integer(n)))
		add(vDefaultLimit, "text", 0, vCall(vHex, randomblob(integer(n))))
	}
	for _, tree := range []*s4qlpb.Expression{
		randomblob(vOperation(vMultiply, integer(8), integer(2))),
		randomblob(vOperation(vSubtract, integer(1), integer(2))),
		randomblob(vOperation(vNegate, integer(-3))),
		randomblob(vOperation(vAdd, integer(math.MaxInt64), integer(1))),
		randomblob(vOperation(vDivide, integer(1), integer(0))),
		randomblob(vOperation(vDivide, integer(7), integer(2))),
	} {
		add(vDefaultLimit, "blob", 0, tree)
	}
	overflow := vOperation(vAdd, integer(math.MaxInt64), integer(1))
	for _, tree := range []*s4qlpb.Expression{
		vOperation(vConcatenate, text("m_"), vCall(vLower, vCall(vHex, randomblob(integer(16))))),
		vCall(vLower, vCall(vHex, randomblob(integer(16)))),
		vOperation(vConcatenate, vCall(vHex, randomblob(integer(2))), vCall(vHex, randomblob(integer(2)))),
		vOperation(vConcatenate, vCall(vHex, randomblob(integer(2))), vCall(vHex, randomblob(integer(3)))),
		vCall(vHex, randomblob(overflow)),
		vOperation(vConcatenate, vCall(vHex, randomblob(integer(0))), vCall(vHex, randomblob(overflow))),
		vOperation(vConcatenate, vCall(vHex, randomblob(overflow)), vCall(vHex, randomblob(integer(0)))),
	} {
		add(vDefaultLimit, "text", 0, tree)
	}
	// At, one below, and one above lowered limits: randomblob fails for a length above the limit, hex
	// for a blob at least half as long, and || for a result longer than the limit.
	for _, limit := range []int{32, 100} {
		for n := int64(limit - 1); n <= int64(limit+1); n++ {
			add(limit, "blob", 0, randomblob(integer(n)))
		}
		for n := int64((limit-1)/2 - 1); n <= int64((limit-1)/2+2); n++ {
			add(limit, "text", 0, vCall(vHex, randomblob(integer(n))))
			add(limit, "text", 0, vCall(vLower, vCall(vHex, randomblob(integer(n)))))
			add(limit, "text", 0, vOperation(vConcatenate, text("m_"), vCall(vLower, vCall(vHex, randomblob(integer(n))))))
		}
		// Two that fail: the left fails first.
		add(limit, "text", 0, vOperation(vConcatenate, vCall(vHex, randomblob(integer(int64(limit)+1))), vCall(vHex, randomblob(integer(0)))))
		add(limit, "text", 0, vOperation(vConcatenate, vCall(vHex, randomblob(integer(0))), vCall(vHex, randomblob(integer(int64(limit)+1)))))
	}

	// Both functions in one tree.
	for _, tree := range []*s4qlpb.Expression{
		strftime(vCall(vHex, randomblob(integer(4)))),
		vOperation(vConcatenate, strftime(text("%s-")), vCall(vLower, vCall(vHex, randomblob(integer(8))))),
		vOperation(vConcatenate, vCall(vHex, randomblob(integer(0))), strftime(text("%Y"))),
	} {
		add(vDefaultLimit, "text", standing, tree)
	}

	// Random trees of every operator and function, at instants of the list, under the default limit
	// and lowered ones. Under the default limit a length of randomblob is a literal of a few bytes, as
	// arithmetic of the integers would give blobs of up to the limit, of a gigabyte, in the file.
	r := rand.New(rand.NewPCG(2, 2))
	var limit int
	ints := []int64{math.MinInt64, -1, 0, 1, 2, 16, 3037000500, math.MaxInt64}
	texts := []string{"", "a", "AbC", "ÀÉÎ", "%", "%Y", "%%", "%Q", "%s", "%j %H", "%f", "m_"}
	var tree func(typ string, depth int) *s4qlpb.Expression
	tree = func(typ string, depth int) *s4qlpb.Expression {
		if depth <= 1 || r.IntN(5) == 0 {
			switch typ {
			case "integer":
				return integer(ints[r.IntN(len(ints))])
			case "blob":
				return randomblob(integer([]int64{1, 2, 16, 0}[r.IntN(4)]))
			}
			return text(texts[r.IntN(len(texts))])
		}
		switch typ {
		case "integer":
			if r.IntN(5) == 0 {
				return vOperation(vNegate, tree("integer", depth-1))
			}
			return vOperation([]int32{vAdd, vSubtract, vMultiply, vDivide}[r.IntN(4)], tree("integer", depth-1), tree("integer", depth-1))
		case "blob":
			if limit == vDefaultLimit {
				return randomblob(integer([]int64{1, 2, 16, 0}[r.IntN(4)]))
			}
			return randomblob(tree("integer", depth-1))
		}
		switch r.IntN(5) {
		case 0:
			return vCall(vLower, tree("text", depth-1))
		case 1:
			if r.IntN(2) == 0 {
				return vCall(vHex, tree("blob", depth-1))
			}
			return vCall(vHex, tree("text", depth-1))
		case 2:
			return strftime(tree("text", depth-1))
		}
		return vOperation(vConcatenate, tree("text", depth-1), tree("text", depth-1))
	}
	for added := 0; added < 1000; {
		typ := []string{"text", "blob"}[r.IntN(2)]
		limit = []int{vDefaultLimit, 32, 100}[r.IntN(3)]
		t := tree(typ, 2+r.IntN(4))
		if t.HasLiteral() {
			continue
		}
		add(limit, typ, instants[r.IntN(len(instants))], t)
		added++
	}

	// A time outside the range again: the error comes after the format is computed, so an error of the
	// format comes first. A format that is NULL is one of strftime, which fails first at that time.
	for _, at := range []int64{0, 464269060800000} {
		add(vDefaultLimit, "text", at, strftime(strftime(text("%Q"))))
		add(vDefaultLimit, "text", at, strftime(vCall(vHex, randomblob(integer(0)))))
		add(vDefaultLimit, "text", at, strftime(vCall(vHex, randomblob(vOperation(vAdd, integer(math.MaxInt64), integer(1))))))
		add(vDefaultLimit, "text", at, strftime(vOperation(vConcatenate, vCall(vHex, randomblob(integer(500))), text("x"))))
		add(32, "text", at, strftime(vCall(vHex, randomblob(integer(16)))))
	}

	// NULL comes before string or blob too big: a format with an unknown specifier or a % at its end
	// gives NULL also where the text before it has grown past the limit, by specifiers that write more
	// than their format and by the room that SQLite asks for before a %J. The format itself is shorter
	// than the limit, since a literal that is longer fails before strftime reads it.
	for _, format := range []string{
		"%J%J%Q",
		"%J%J%",
		strings.Repeat("%Y", 10) + "%Q",
		strings.Repeat("%Y", 10) + "%",
	} {
		add(32, "text", standing, strftime(text(format)))
	}
	return vs
}

// vectorsOfCurrentTime of the third section: date, time, datetime, unixepoch, and julianday at the
// edges of the calendar and of the range of SQLite's date and time functions, and in years before 0,
// outside that range, and as the operands of every operator and function that takes them.
func vectorsOfCurrentTime() []vector {
	var vs []vector
	add := func(typ string, now int64, tree *s4qlpb.Expression) {
		vs = append(vs, vector{limit: vDefaultLimit, typ: typ, tree: tree, now: now})
	}
	types := map[int32]string{vDate: "text", vTime: "text", vDatetime: "text", vUnixepoch: "integer", vJulianday: "real"}
	standing := vJulian(time.Date(2026, 12, 4, 13, 14, 15, 678_000_000, time.UTC))
	for _, at := range []int64{
		vJulian(time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(1970, 1, 1, 0, 0, 0, 999_000_000, time.UTC)),
		vJulian(time.Date(1969, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(1900, 2, 28, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(2000, 2, 29, 0, 0, 0, 1_000_000, time.UTC)),
		vJulian(time.Date(2026, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(2038, 1, 19, 3, 14, 8, 0, time.UTC)),
		vJulian(time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)),
		vJulian(time.Date(-1, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		vJulian(time.Date(-999, 6, 7, 8, 9, 10, 0, time.UTC)),
		vJulian(time.Date(-1000, 6, 7, 8, 9, 10, 0, time.UTC)),
		vJulian(time.Date(9999, 12, 31, 23, 59, 59, 999_000_000, time.UTC)),
		1, 43_200_000, 464269060799999, standing,
		// Outside the range, where SQLite gives NULL.
		0, -1, 464269060800000,
	} {
		for f := int32(vDate); f <= vJulianday; f++ {
			add(types[f], at, vCall(f))
		}
	}
	text := func(s string) *s4qlpb.Expression { return vLiteral(s) }
	integer := func(n int64) *s4qlpb.Expression { return vLiteral(n) }
	for _, tree := range []*s4qlpb.Expression{
		vCall(vLower, vCall(vDatetime)), vCall(vHex, vCall(vDate)), vCall(vStrftime, vCall(vTime)),
		vOperation(vConcatenate, vCall(vDate), vOperation(vConcatenate, text("T"), vCall(vTime))),
		vOperation(vConcatenate, vCall(vStrftime, text("%Y/")), vCall(vDatetime)),
	} {
		add("text", standing, tree)
	}
	for _, tree := range []*s4qlpb.Expression{
		vOperation(vSubtract, vCall(vUnixepoch), integer(86400)), vOperation(vMultiply, vCall(vUnixepoch), integer(1000)),
		vOperation(vDivide, vCall(vUnixepoch), integer(60)), vOperation(vNegate, vCall(vUnixepoch)),
		vOperation(vAdd, vCall(vUnixepoch), integer(math.MaxInt64)), vOperation(vDivide, vCall(vUnixepoch), integer(0)),
	} {
		add("integer", standing, tree)
	}
	for _, tree := range []*s4qlpb.Expression{
		vOperation(vAdd, vCall(vJulianday), vLiteral(0.5)), vOperation(vSubtract, vCall(vJulianday), vCall(vJulianday)),
		vOperation(vMultiply, vCall(vJulianday), integer(24)), vOperation(vNegate, vCall(vJulianday)),
		vOperation(vAdd, vCall(vUnixepoch), vCall(vJulianday)), vOperation(vMultiply, vCall(vJulianday), vLiteral(math.MaxFloat64)),
	} {
		add("real", standing, tree)
	}
	return vs
}

// vectorsOfChoices of the fourth section: every comparison, test for NULL, and list of the edges of each
// type and NULL, AND of every pair of truths, each function that gives one of its arguments and both
// forms of CASE, with an operand that fails where it is computed and where it is not; and random trees
// of every operator and function but those that read the host.
func vectorsOfChoices() []vector {
	var vs []vector
	add := func(typ string, tree *s4qlpb.Expression) {
		vs = append(vs, vector{limit: vDefaultLimit, typ: typ, tree: tree})
	}
	null := vLiteral(nil)
	text := func(s string) *s4qlpb.Expression { return vLiteral(s) }
	integer := func(n int64) *s4qlpb.Expression { return vLiteral(n) }
	truth := func(condition *s4qlpb.Expression) *s4qlpb.Expression {
		return vOperation(vCase, condition, text("true"), text("not true"))
	}
	values := map[string][]any{
		"integer": {int64(math.MinInt64), int64(-1), int64(0), int64(1), int64(math.MaxInt64), nil},
		"real":    {-1e308, -0.5, 0.0, math.SmallestNonzeroFloat64, 0.1, 1e308, nil},
		"text":    {"", "a", "A", "ab", "é", "\x7f", nil},
		"blob":    {[]byte{}, []byte{0}, []byte{0, 1}, []byte{255}, nil},
	}
	for _, typ := range []string{"integer", "real", "text", "blob"} {
		for _, a := range values[typ] {
			for _, b := range values[typ] {
				for o := int32(vEqual); o <= vGreaterEq; o++ {
					add("text", truth(vOperation(o, vLiteral(a), vLiteral(b))))
				}
				for o := int32(vIn); o <= vNotIn; o++ {
					add("text", truth(vOperation(o, vLiteral(a), vLiteral(b), null)))
					add("text", truth(vOperation(o, vLiteral(a), vLiteral(values[typ][1]), vLiteral(b))))
				}
				if a == nil && b == nil {
					continue
				}
				for _, f := range []int32{vCoalesce, vIfnull, vNullif} {
					if f != vNullif || a != nil {
						add(typ, vCall(f, vLiteral(a), vLiteral(b)))
					}
				}
			}
			for o := int32(vIsNull); o <= vIsNotNull; o++ {
				add("text", truth(vOperation(o, vCall(vCoalesce, vLiteral(a), null))))
			}
		}
	}
	yes, no, unknown := vOperation(vEqual, integer(1), integer(1)), vOperation(vEqual, integer(1), integer(2)), vOperation(vEqual, integer(1), null)
	fails := vOperation(vDivide, integer(1), integer(0))
	conditions := []*s4qlpb.Expression{yes, no, unknown, vOperation(vLess, fails, integer(1))}
	for _, a := range conditions {
		for _, b := range conditions {
			add("text", truth(vOperation(vAnd, a, b)))
			add("text", truth(vOperation(vAnd, a, yes, b)))
			for _, f := range []int32{vIif, vIf} {
				add("integer", vCall(f, a, integer(1), b, integer(2)))
				add("integer", vCall(f, a, integer(1), b, integer(2), integer(3)))
				add("integer", vCall(f, a, fails, b, integer(2), fails))
			}
			add("integer", vOperation(vCase, a, integer(1), b, integer(2)))
			add("integer", vOperation(vCase, a, integer(1), b, null, integer(3)))
			add("integer", vOperation(vCase, a, fails, b, integer(2), fails))
		}
	}
	operands := []*s4qlpb.Expression{integer(1), integer(2), null, fails}
	for _, a := range operands {
		for _, b := range operands {
			for _, c := range operands {
				if a != null || b != null || c != null {
					add("integer", vCall(vCoalesce, a, b, c))
				}
				add("text", vOperation(vCaseOf, a, b, text("first"), c, text("second"), text("neither")))
				add("text", vOperation(vCaseOf, a, b, text("first"), c, text("second")))
			}
			if a != null {
				add("integer", vCall(vNullif, a, b))
			}
		}
	}

	// Random trees that the format takes.
	r := rand.New(rand.NewPCG(3, 3))
	leaves := map[string][]any{"integer": {int64(math.MinInt64), int64(-1), int64(0), int64(1), int64(2), int64(3037000500), int64(math.MaxInt64)},
		"real": {-1.5, 0.0, 0.5, 1.0, 1e308}, "text": {"", "a", "b", "AbC", "é"}, "blob": {[]byte{}, []byte{1}, []byte{1, 255}}}
	var tree, condition func(typ string, depth int) *s4qlpb.Expression
	chosen := func(typ string, depth int) *s4qlpb.Expression {
		if r.IntN(6) == 0 {
			return null
		}
		return tree(typ, depth)
	}
	condition = func(_ string, depth int) *s4qlpb.Expression {
		typ := []string{"integer", "integer", "real", "text", "blob"}[r.IntN(5)]
		switch r.IntN(7) {
		case 0:
			return vOperation(vAnd, vOperation(vEqual, tree(typ, depth-1), chosen(typ, depth-1)), vOperation(vNotEqual, tree(typ, depth-1), tree(typ, depth-1)))
		case 1:
			return vOperation([]int32{vIsNull, vIsNotNull}[r.IntN(2)], vCall(vCoalesce, chosen(typ, depth-1), tree(typ, depth-1)))
		case 2:
			return vOperation([]int32{vIn, vNotIn}[r.IntN(2)], tree(typ, depth-1), chosen(typ, depth-1), tree(typ, 1))
		}
		return vOperation(vEqual+int32(r.IntN(6)), chosen(typ, depth-1), tree(typ, depth-1))
	}
	tree = func(typ string, depth int) *s4qlpb.Expression {
		if depth <= 1 || r.IntN(6) == 0 {
			return vLiteral(leaves[typ][r.IntN(len(leaves[typ]))])
		}
		switch r.IntN(8) {
		case 0:
			return vCall(vCoalesce, chosen(typ, depth-1), chosen(typ, depth-1), tree(typ, depth-1))
		case 1:
			return vCall(vIfnull, chosen(typ, depth-1), tree(typ, depth-1))
		case 2:
			return vCall(vNullif, tree(typ, depth-1), chosen(typ, depth-1))
		case 3:
			return vCall([]int32{vIif, vIf}[r.IntN(2)], condition("", depth-1), tree(typ, depth-1), chosen(typ, depth-1))
		case 4:
			return vOperation(vCase, condition("", depth-1), chosen(typ, depth-1), condition("", depth-1), tree(typ, depth-1))
		case 5:
			of := []string{"integer", "text"}[r.IntN(2)]
			return vOperation(vCaseOf, tree(of, depth-1), chosen(of, depth-1), tree(typ, depth-1), tree(of, depth-1), chosen(typ, depth-1), tree(typ, depth-1))
		}
		switch typ {
		case "text":
			if r.IntN(3) == 0 {
				return vCall([]int32{vLower, vHex}[r.IntN(2)], tree("text", depth-1))
			}
			return vOperation(vConcatenate, tree("text", depth-1), tree("text", depth-1))
		case "blob":
			return vLiteral(leaves["blob"][r.IntN(3)])
		}
		if r.IntN(5) == 0 {
			return vOperation(vNegate, tree(typ, depth-1))
		}
		return vOperation([]int32{vAdd, vSubtract, vMultiply, vDivide}[r.IntN(4)], tree(typ, depth-1), tree(typ, depth-1))
	}
	for added := 0; added < 1000; {
		typ := []string{"integer", "integer", "real", "text", "blob"}[r.IntN(5)]
		t := tree(typ, 3+r.IntN(3))
		if !vectorChooses(t) {
			continue
		}
		b, err := format.MarshalExpression(t)
		if err != nil {
			panic(err)
		}
		// An expression that is NULL in each of its choices is of no type.
		if _, err := format.UnmarshalDefault(vectorTypes[typ], b); err != nil {
			continue
		}
		add(typ, t)
		added++
	}
	return vs
}

// vectorsOfFunctions of the fifth section: each function of a text, of a blob, and of a number on the
// edges of each argument, each cast of the edges of each type and of NULL, min and max of every two
// edges, the functions that write a text at, one below, and one above a lowered length limit, and
// random trees of these functions with the operators, || and lower.
func vectorsOfFunctions() []vector {
	var vs []vector
	limited := func(limit int, typ string, tree *s4qlpb.Expression) {
		vs = append(vs, vector{limit: limit, typ: typ, tree: tree})
	}
	add := func(typ string, tree *s4qlpb.Expression) { limited(vDefaultLimit, typ, tree) }
	values := map[string][]any{
		"integer": {int64(math.MinInt64), int64(math.MinInt64 + 1), int64(-3), int64(-1), int64(0), int64(1), int64(2), int64(5), int64(9007199254740993), int64(math.MaxInt64)},
		"real": {-1e308, -9223372036854775808.0, -2.5, -0.5, 0.0, math.SmallestNonzeroFloat64, 0.1, 0.5, 1.005, 2.675, 1e15, 1e16, 4503599627370495.5,
			9223372036854775807.0, 123456789.12345679, 1e308},
		"text": {"", "a", "ABCxabc", " \t a b  ", "éaéßİ", "日本語😀", "\ufffe\uffff", "12", " -34.9e1x", "+0x1F", "9223372036854775808", "-9223372036854775809",
			"1e400", ".5", "5.", "1e", "inf", "0.1000000000000000055511151231257827"},
		"blob": {[]byte{}, []byte("a"), []byte("été"), []byte(" 42 "), []byte{0xff}, []byte("4\x005"), []byte{0xe2, 0x82}, []byte{0, 1, 2, 3, 4}},
	}
	names := []string{"integer", "real", "text", "blob"}
	casts := map[string]int32{"integer": vCastInteger, "real": vCastReal, "text": vCastText, "blob": vCastBlob}
	null := vLiteral(nil)
	for _, typ := range names {
		add(typ, vCall(casts[typ], null))
		add("text", vCall(vTypeof, vCall(casts[typ], null)))
		for _, from := range names {
			for _, v := range values[from] {
				add(typ, vCall(casts[typ], vLiteral(v)))
			}
		}
		for _, a := range values[typ] {
			add("text", vCall(vTypeof, vLiteral(a)))
			for _, b := range append(values[typ], nil) {
				add(typ, vCall(vMin, vLiteral(a), vLiteral(b)))
				add(typ, vCall(vMax, vLiteral(a), vLiteral(b)))
			}
			add(typ, vCall(vMin, vLiteral(a), vLiteral(values[typ][2]), vLiteral(values[typ][3])))
			add(typ, vCall(vMax, vLiteral(a), vLiteral(values[typ][2]), vLiteral(values[typ][3])))
		}
	}
	add("text", vCall(vTypeof, null))
	for _, typ := range []string{"text", "blob"} {
		for _, a := range values[typ] {
			add("integer", vCall(vLength, vLiteral(a)))
			add("integer", vCall(vOctetLength, vLiteral(a)))
			for _, from := range values["integer"] {
				add(typ, vCall(vSubstr, vLiteral(a), vLiteral(from)))
				add(typ, vCall(vSubstring, vLiteral(a), vLiteral(from), vLiteral(int64(2))))
				add(typ, vCall(vSubstr, vLiteral(a), vLiteral(int64(2)), vLiteral(from)))
				add(typ, vCall(vSubstr, vLiteral(a), vLiteral(int64(-2)), vLiteral(from)))
			}
			for _, b := range values[typ] {
				add("integer", vCall(vInstr, vLiteral(a), vLiteral(b)))
			}
		}
	}
	parts := []string{"", "a", "é", " ", "aé", "xb", "\ufffd", "日😀"}
	for _, a := range values["text"] {
		add("text", vCall(vUpper, vLiteral(a)))
		add("integer", vCall(vUnicode, vLiteral(a)))
		for _, f := range []int32{vTrim, vLtrim, vRtrim} {
			add("text", vCall(f, vLiteral(a)))
			for _, set := range parts {
				add("text", vCall(f, vLiteral(a), vLiteral(set)))
			}
		}
		for _, part := range parts {
			add("integer", vCall(vInstr, vLiteral(a), vLiteral(part)))
			add("text", vCall(vReplace, vLiteral(a), vLiteral(part), vLiteral("")))
			add("text", vCall(vReplace, vLiteral(a), vLiteral(part), vLiteral("<é>")))
		}
	}
	for _, typ := range []string{"integer", "real"} {
		for _, a := range values[typ] {
			add(typ, vCall(vAbs, vLiteral(a)))
			add("real", vCall(vRound, vLiteral(a)))
			for _, digits := range []int64{math.MinInt64, -1, 0, 1, 2, 14, 15, 16, 17, 30, 31, math.MaxInt64} {
				add("real", vCall(vRound, vLiteral(a), vLiteral(digits)))
			}
		}
	}
	for _, c := range []int64{math.MinInt64, -1, 0, 1, 65, 0x7f, 0x80, 0x7ff, 0x800, 0xd7ff, 0xd800, 0xdfff, 0xe000, 0xfffd, 0xfffe, 0xffff, 0x10000, 0x10ffff, 0x110000, math.MaxInt64} {
		add("text", vCall(vChar, vLiteral(c)))
		add("text", vCall(vChar, vLiteral(int64(97)), vLiteral(c), vLiteral(int64(98))))
	}

	// The limit counts the bytes of a result, and those of the text of upper.
	const limit = 32
	letters := func(n int) *s4qlpb.Expression { return vLiteral(strings.Repeat("a", n)) }
	for n := limit - 2; n <= limit+1; n++ {
		limited(limit, "text", vCall(vUpper, letters(n)))
		limited(limit, "text", vCall(vTrim, letters(n)))
		limited(limit, "integer", vCall(vLength, vOperation(vConcatenate, letters(n/2), letters(n-n/2))))
		limited(limit, "text", vCall(vReplace, vLiteral("bb"), vLiteral("b"), letters(n/2)))
		limited(limit, "text", vCall(vReplace, letters(n), vLiteral("a"), vLiteral("b")))
		limited(limit, "text", vCall(vReplace, letters(n-10), vLiteral("a"), vLiteral("")))
		limited(limit, "blob", vCall(vCastBlob, letters(n)))
	}
	for n := range 14 {
		var points []*s4qlpb.Expression
		for range n {
			points = append(points, vLiteral(int64(0x1f600)))
		}
		if n > 0 {
			limited(limit, "text", vCall(vChar, points...))
		}
		limited(limit, "text", vCall(vTrim, vLiteral("abc"), letters(n)))
	}

	// Random trees that the format takes, with one of these functions at the root.
	r := rand.New(rand.NewPCG(4, 4))
	var tree func(typ string, depth int) *s4qlpb.Expression
	computed := func(typ string, depth int) *s4qlpb.Expression {
		of := func(typ string) *s4qlpb.Expression { return tree(typ, depth-1) }
		bytes := []string{"text", "text", "blob"}[r.IntN(3)]
		small := func() *s4qlpb.Expression {
			if r.IntN(3) == 0 {
				return of("integer")
			}
			return vLiteral(int64(r.IntN(9) - 4))
		}
		switch r.IntN(6) {
		case 0:
			return vCall(casts[typ], of(names[r.IntN(4)]))
		case 1:
			return vCall([]int32{vMin, vMax}[r.IntN(2)], of(typ), of(typ), of(typ))
		}
		switch typ {
		case "integer":
			switch r.IntN(5) {
			case 0:
				return vCall(vLength, of(bytes))
			case 1:
				return vCall(vOctetLength, of(bytes))
			case 2:
				return vCall(vInstr, of(bytes), of(bytes))
			case 3:
				return vCall(vUnicode, of("text"))
			}
			return vCall(vAbs, of("integer"))
		case "real":
			if r.IntN(3) == 0 {
				return vCall(vAbs, of("real"))
			}
			return vCall(vRound, of([]string{"integer", "real"}[r.IntN(2)]), small())
		case "blob":
			return vCall([]int32{vSubstr, vSubstring}[r.IntN(2)], of("blob"), small(), small())
		}
		switch r.IntN(7) {
		case 0:
			return vCall(vUpper, of("text"))
		case 1:
			return vCall(vSubstr, of("text"), small())
		case 2:
			return vCall(vSubstring, of("text"), small(), small())
		case 3:
			return vCall(vReplace, of("text"), of("text"), of("text"))
		case 4:
			return vCall([]int32{vTrim, vLtrim, vRtrim}[r.IntN(3)], of("text"), of("text"))
		case 5:
			return vCall(vChar, small(), vLiteral(int64(0x60+r.IntN(200))))
		}
		return vCall(vTypeof, of(names[r.IntN(4)]))
	}
	tree = func(typ string, depth int) *s4qlpb.Expression {
		if depth <= 1 || r.IntN(5) == 0 {
			return vLiteral(values[typ][r.IntN(len(values[typ]))])
		}
		switch {
		case typ == "blob", r.IntN(4) > 0:
			return computed(typ, depth)
		case typ == "text" && r.IntN(3) == 0:
			return vCall(vLower, tree("text", depth-1))
		case typ == "text":
			return vOperation(vConcatenate, tree("text", depth-1), tree("text", depth-1))
		}
		return vOperation([]int32{vAdd, vSubtract, vMultiply, vDivide}[r.IntN(4)], tree(typ, depth-1), tree(typ, depth-1))
	}
	for range 1500 {
		typ := names[r.IntN(4)]
		add(typ, computed(typ, 2+r.IntN(3)))
	}
	return vs
}

// vectorReads of the tree: what it reads of the host, as the field of a line of [vectorsFile]
// writes it, at the instant now, or "" for a tree that reads nothing.
func vectorReads(tree *s4qlpb.Expression, now int64) string {
	var reads []string
	if vectorCalls(tree, vStrftime) || vectorCalls(tree, vDate) || vectorCalls(tree, vTime) || vectorCalls(tree, vDatetime) ||
		vectorCalls(tree, vUnixepoch) || vectorCalls(tree, vJulianday) {
		reads = append(reads, fmt.Sprint("now=", now))
	}
	if vectorCalls(tree, vRandomblob) {
		reads = append(reads, "random=fixed")
	}
	return strings.Join(reads, " ")
}

// vectorCalls reports whether the tree calls the function of the number.
func vectorCalls(tree *s4qlpb.Expression, number int32) bool {
	if tree.HasCall() && tree.GetCall().GetFunction() == s4qlpb.Function(number) {
		return true
	}
	return slices.ContainsFunc(slices.Concat(tree.GetOperation().GetOperands(), tree.GetCall().GetArguments()), func(o *s4qlpb.Expression) bool {
		return vectorCalls(o, number)
	})
}

// vectorChooses reports whether the tree has a CASE or a function that gives one of its arguments.
func vectorChooses(tree *s4qlpb.Expression) bool {
	if o := tree.GetOperation().GetOperator(); o == vCase || o == vCaseOf {
		return true
	}
	return slices.ContainsFunc([]int32{vCoalesce, vIfnull, vNullif, vIif, vIf}, func(f int32) bool { return vectorCalls(tree, f) }) ||
		slices.ContainsFunc(slices.Concat(tree.GetOperation().GetOperands(), tree.GetCall().GetArguments()), vectorChooses)
}

// vectorComputes reports whether the tree calls a function of [vectorsOfFunctions].
func vectorComputes(tree *s4qlpb.Expression) bool {
	for f := int32(vLength); f <= vMax; f++ {
		if vectorCalls(tree, f) {
			return true
		}
	}
	return false
}

// vectorLine of the vector, with what the engine computes for it.
func vectorLine(t *testing.T, v vector) string {
	t.Helper()
	b, err := format.MarshalExpression(v.tree)
	is.NotError(t, err)
	result := vectorResult(t, v.tree, v.limit, v.now)
	if reads := vectorReads(v.tree, v.now); reads != "" {
		return fmt.Sprintf("%v\t%v\t%x\t%v\t%v", v.limit, v.typ, b, reads, result)
	}
	return fmt.Sprintf("%v\t%v\t%x\t%v", v.limit, v.typ, b, result)
}

// vectorResult of the tree under the limit, at the instant now, with the bytes of
// [fixedrandom.Fill], as the engine computes it: the kind of the value and the value, as
// [vectorValue] writes it, or "error" and the error of the evaluator, without its offset, which a
// tree has none of.
func vectorResult(t *testing.T, tree *s4qlpb.Expression, limit int, now int64) string {
	t.Helper()
	v, err := engine.ComputeDefault(tree, limit, expr.Env{Now: func() time.Time { return vInstant(now) }, Random: fixedrandom.Fill})
	if err != nil {
		ee, ok := errors.AsType[*expr.Error](err)
		if !ok {
			t.Fatalf("the engine computes the tree %v with an error that is not of the evaluator: %v", engine.TreeText(tree, vectorText), err)
		}
		return "error " + strings.TrimSuffix(ee.Error(), fmt.Sprintf(" (at offset %v)", ee.Span.Start))
	}
	return vectorValue(v)
}

// vectorValue of a value of a tree: its kind and its value, an integer in decimal, a real as Go's
// shortest text of it, which reads back as the same bits, text quoted as Go quotes it, and a blob in
// hexadecimal; or "null".
func vectorValue(v *s4qlpb.Value) string {
	switch v.WhichKind() {
	case s4qlpb.Value_Null_case:
		return "null"
	case s4qlpb.Value_Blob_case:
		return "blob " + hex.EncodeToString(v.GetBlob())
	case s4qlpb.Value_Integer_case:
		return fmt.Sprint("integer ", v.GetInteger())
	case s4qlpb.Value_Real_case:
		return realText(v.GetReal())
	case s4qlpb.Value_Text_case:
		return "text " + strconv.Quote(v.GetText())
	}
	return fmt.Sprint("kind ", v.WhichKind())
}

// vectorText of a literal of a tree, for a message.
func vectorText(v *s4qlpb.Value) string {
	switch v.WhichKind() {
	case s4qlpb.Value_Blob_case:
		return blobText(v.GetBlob())
	}
	return vectorValue(v)
}

// vectorTypes are the types of the columns that hold the values of a tree of each type.
var vectorTypes = map[string]s4qlpb.Type{"integer": s4qlpb.Type_TYPE_INTEGER, "real": s4qlpb.Type_TYPE_REAL, "text": s4qlpb.Type_TYPE_TEXT,
	"blob": s4qlpb.Type_TYPE_BLOB}

// The operators and the functions of the enumerations, by their numbers, as SQLite's expressions
// have them. This is the meaning of each number, written once, apart from the tables of the engine.
var (
	vectorOperators = map[s4qlpb.Operator]stmt.ExpressionKind{
		vNegate: stmt.ExprNegate, vAdd: stmt.ExprAdd, vSubtract: stmt.ExprSubtract, vMultiply: stmt.ExprMultiply, vDivide: stmt.ExprDivide,
		vConcatenate: stmt.ExprConcat,
		vEqual:       stmt.ExprCompare, vNotEqual: stmt.ExprCompare, vLess: stmt.ExprCompare, vLessEqual: stmt.ExprCompare, vGreater: stmt.ExprCompare, vGreaterEq: stmt.ExprCompare,
		vIsNull: stmt.ExprIsNull, vIsNotNull: stmt.ExprIsNull, vIn: stmt.ExprIn, vNotIn: stmt.ExprIn, vAnd: stmt.ExprAnd, vCase: stmt.ExprCase, vCaseOf: stmt.ExprMatch,
	}
	// vectorComparisons are the operators of the nodes that have one beside their kind.
	vectorComparisons = map[s4qlpb.Operator]stmt.Operator{vEqual: stmt.OpEqual, vNotEqual: stmt.OpNotEqual, vLess: stmt.OpLess, vLessEqual: stmt.OpLessOrEqual,
		vGreater: stmt.OpGreater, vGreaterEq: stmt.OpGreaterOrEqual, vIsNull: stmt.OpIsNull, vIsNotNull: stmt.OpIsNotNull, vIn: stmt.OpIn, vNotIn: stmt.OpNotIn}
	vectorFunctions = map[s4qlpb.Function]stmt.Function{vLower: stmt.FuncLower, vHex: stmt.FuncHex, vStrftime: stmt.FuncStrftime, vRandomblob: stmt.FuncRandomblob,
		vDate: stmt.FuncDate, vTime: stmt.FuncTime, vDatetime: stmt.FuncDatetime, vUnixepoch: stmt.FuncUnixepoch, vJulianday: stmt.FuncJulianday,
		vCoalesce: stmt.FuncCoalesce, vIfnull: stmt.FuncIfnull, vNullif: stmt.FuncNullif, vIif: stmt.FuncIif, vIf: stmt.FuncIf,
		vLength: stmt.FuncLength, vUpper: stmt.FuncUpper, vSubstr: stmt.FuncSubstr, vSubstring: stmt.FuncSubstring, vReplace: stmt.FuncReplace,
		vTrim: stmt.FuncTrim, vLtrim: stmt.FuncLtrim, vRtrim: stmt.FuncRtrim, vInstr: stmt.FuncInstr, vAbs: stmt.FuncAbs, vRound: stmt.FuncRound,
		vUnicode: stmt.FuncUnicode, vChar: stmt.FuncChar, vTypeof: stmt.FuncTypeof, vOctetLength: stmt.FuncOctetLength,
		vCastInteger: stmt.FuncCastInteger, vCastReal: stmt.FuncCastReal, vCastText: stmt.FuncCastText, vCastBlob: stmt.FuncCastBlob,
		vMin: stmt.FuncMin, vMax: stmt.FuncMax}
)

// vectorExpression of the tree, by [vectorOperators] and [vectorFunctions].
func vectorExpression(t *testing.T, tree *s4qlpb.Expression) stmt.Expression {
	t.Helper()
	var operands []stmt.Expression
	var of []*s4qlpb.Expression
	switch {
	case tree.HasLiteral():
		var v stmt.Value
		switch l := tree.GetLiteral(); l.WhichKind() {
		case s4qlpb.Value_Integer_case:
			v = stmt.Integer(l.GetInteger())
		case s4qlpb.Value_Real_case:
			v = stmt.Real(l.GetReal())
		case s4qlpb.Value_Text_case:
			v = stmt.Text(l.GetText())
		case s4qlpb.Value_Blob_case:
			v = stmt.Blob(l.GetBlob())
		case s4qlpb.Value_Null_case:
			v = stmt.Null{}
		}
		return stmt.Expression{Kind: stmt.ExprValue, Value: v}
	case tree.HasOperation():
		of = tree.GetOperation().GetOperands()
	default:
		of = tree.GetCall().GetArguments()
	}
	for _, o := range of {
		operands = append(operands, vectorExpression(t, o))
	}
	if tree.HasCall() {
		f, ok := vectorFunctions[tree.GetCall().GetFunction()]
		is.True(t, ok, fmt.Sprint("no meaning for the function ", tree.GetCall().GetFunction()))
		return stmt.Expression{Kind: stmt.ExprCall, Function: f, Operands: operands}
	}
	kind, ok := vectorOperators[tree.GetOperation().GetOperator()]
	is.True(t, ok, fmt.Sprint("no meaning for the operator ", tree.GetOperation().GetOperator()))
	return stmt.Expression{Kind: kind, Operator: vectorComparisons[tree.GetOperation().GetOperator()], Operands: operands}
}

// vectorOfSQLite checks the result that the engine gives for the vector v, as [vectorResult]
// writes it, against SQLite, on oracles under the limit of v, without one for the walk of
// [stmttest.ConstantFailure]: what is wrong, or "". A value must be SQLite's value of the
// expression of the tree, as [vectorExpression] reads it and [stmttest.ExpressionText] writes it,
// of the same kind and the same bits, of the type of the tree, and the walk must find no quirk on
// the way to it. A text that is too long must be SQLite's `string or blob too big`, and, unless a
// literal of the tree is longer than the limit, which fails before anything is computed, at the
// call or the concatenation where the walk finds it, from SQLite's lengths of its operands.
// An evaluation error must be the first operator, in s4ql's order, whose result in SQLite shows the
// quirk of its kind, as the walk finds it, and SQLite's value of the whole tree must be one that
// s4ql refuses: of a tree of integers a real or NULL, and NULL for a division by zero. A time
// outside the range must be one where SQLite's 'now' is NULL. The clocks of the oracles
// must stand at the instant of v, and their randomblob give the bytes of [fixedrandom.Fill].
func vectorOfSQLite(t *testing.T, v vector, result string, o *oracle, walk func(src string, args []any) ([]string, error)) string {
	t.Helper()
	e := vectorExpression(t, v.tree)
	text, args := stmttest.ExpressionText(e, nil)
	// The name of the column is its alias, and not the text of the expression, which SQLite refuses
	// as too big where it is longer than the limit.
	a := o.run(t, "select "+text+" as v", args...)
	var value string
	if a.err == "" {
		is.Equal(t, 1, len(a.rows))
		switch row := a.rows[0]; {
		case row == "null", strings.HasPrefix(row, "real "):
			value = row
		case strings.HasPrefix(row, `"`):
			value = "text " + row
		case strings.HasPrefix(row, "x'"):
			value = "blob " + strings.TrimSuffix(strings.TrimPrefix(row, "x'"), "'")
		default:
			value = "integer " + row
		}
	}
	failure := func(limit int) *stmttest.Failure {
		t.Helper()
		f, err := stmttest.ExpressionFailure(e, nil, limit, walk)
		is.NotError(t, err)
		return f
	}
	message, failed := strings.CutPrefix(result, "error ")
	if !failed {
		switch f := failure(v.limit); {
		case a.err != "" || value != result:
			return fmt.Sprintf("SQLite gives %v%v", a.err, value)
		case result == "null" && !vectorCalls(v.tree, vStrftime) && !vectorChooses(v.tree) && !vectorComputes(v.tree):
			return "a tree without strftime, a choice, and a function that gives NULL gives NULL"
		case result != "null" && !strings.HasPrefix(result, v.typ+" "):
			return "the value is not of the type of the tree"
		case f != nil:
			// SQLite's value passes through a result that s4ql refuses, such as an overflow that a later
			// operator makes a real, or an infinity that a division makes 0.
			return fmt.Sprintf("SQLite shows the quirk of %v in %v on the way", f.Kind, f.Op)
		}
		return ""
	}
	if strings.HasPrefix(message, expr.ErrTimeRange.Error()) {
		if now := o.run(t, "select strftime('%Y', 'now')"); now.err != "" || len(now.rows) != 1 || now.rows[0] != "null" {
			return fmt.Sprintf("SQLite's 'now' is %v%v, within the range", now.err, now.rows)
		}
		if a.err != "" {
			return fmt.Sprintf("SQLite gives %v", a.err)
		}
		return ""
	}
	if strings.HasPrefix(message, expr.ErrTooLong.Error()) {
		if a.err != tooBig {
			return fmt.Sprintf("SQLite gives %v%v, and not %v", a.err, value, tooBig)
		}
		if strings.HasSuffix(message, " in a literal") {
			if !vectorLongLiteral(v.tree, v.limit) {
				return "no literal of the tree is longer than the limit"
			}
			return ""
		}
	}
	limit := 0
	if strings.HasPrefix(message, expr.ErrTooLong.Error()) {
		limit = v.limit
	}
	f := failure(limit)
	if f == nil {
		return "SQLite shows no quirk of an operator"
	}
	if due := strings.TrimSuffix((&expr.Error{Kind: f.Kind, Op: f.Op, Function: f.Function}).Error(), " (at offset 0)"); due != message {
		return fmt.Sprintf("SQLite shows the quirk of %q first", due)
	}
	if f.Kind == expr.ErrTooLong {
		return ""
	}
	switch {
	case vectorChooses(v.tree), vectorComputes(v.tree):
		// An operator that fails may be compared or be read by a function, so SQLite's value of the whole
		// tree is any, and [stmttest.ExpressionText] keeps the smallest integer from abs, which the walk
		// finds by SQLite's value of its argument.
		return ""
	case v.typ == "text" || v.typ == "blob":
		// The arithmetic of a tree of text or a blob is in the length of a randomblob, which turns the
		// quirk that the walk shows into a blob of one byte, for NULL or a length below 1, or of the
		// integer part of a real, which may be too long: SQLite's value of the whole tree is any.
		if !vectorCalls(v.tree, vRandomblob) {
			return "a tree of text without randomblob fails with an evaluation error"
		}
		return ""
	case a.err != "":
		return fmt.Sprintf("SQLite gives %v", a.err)
	case v.typ == "integer" && value != "null" && !strings.HasPrefix(value, "real "),
		f.Kind == expr.ErrDivisionByZero && value != "null":
		return fmt.Sprintf("SQLite computes the tree to %v, which s4ql does not refuse", value)
	}
	return ""
}

// vectorLongLiteral reports whether a text or a blob literal of the tree is longer than limit bytes.
func vectorLongLiteral(tree *s4qlpb.Expression, limit int) bool {
	if l := tree.GetLiteral(); l != nil {
		return len(l.GetText()) > limit || len(l.GetBlob()) > limit
	}
	return slices.ContainsFunc(slices.Concat(tree.GetOperation().GetOperands(), tree.GetCall().GetArguments()), func(o *s4qlpb.Expression) bool {
		return vectorLongLiteral(o, limit)
	})
}

// vectorLines of the file at path, each as it is, and the lines that are vectors.
func vectorLines(t *testing.T, path string) (all, vectors []string) {
	t.Helper()
	b, err := os.ReadFile(path)
	is.NotError(t, err)
	all = strings.SplitAfter(string(b), "\n")
	for _, line := range all {
		if line != "" && !strings.HasPrefix(line, "#") {
			vectors = append(vectors, strings.TrimSuffix(line, "\n"))
		}
	}
	return all, vectors
}

// TestDefault_vectors computes every tree of [vectorsFile], which a reader takes for a column of its
// type, and compares with the value or the error that the line records: a line that fails is a
// change of the meaning of a stored operator or function.
func TestDefault_vectors(t *testing.T) {
	t.Run("should compute every tree of the vectors to the value or the error that it records", func(t *testing.T) {
		_, lines := vectorLines(t, vectorsFile)
		is.True(t, len(lines) > 1000, fmt.Sprint(len(lines), " vectors"))
		operators, functions := map[s4qlpb.Operator]bool{}, map[s4qlpb.Function]bool{}
		var walk func(e *s4qlpb.Expression)
		walk = func(e *s4qlpb.Expression) {
			for _, o := range slices.Concat(e.GetOperation().GetOperands(), e.GetCall().GetArguments()) {
				walk(o)
			}
			if e.HasOperation() {
				operators[e.GetOperation().GetOperator()] = true
			}
			if e.HasCall() {
				functions[e.GetCall().GetFunction()] = true
			}
		}
		failed := 0
		for n, line := range lines {
			fields := strings.Split(line, "\t")
			is.True(t, len(fields) == 4 || len(fields) == 5, line)
			limit, err := strconv.Atoi(fields[0])
			is.NotError(t, err, line)
			b, err := hex.DecodeString(fields[2])
			is.NotError(t, err, line)
			tree, err := format.UnmarshalDefault(vectorTypes[fields[1]], b)
			is.NotError(t, err, line)
			walk(tree)
			// The field of what the tree reads is there exactly where it reads the host, and names
			// exactly what it reads.
			var now int64
			reads := ""
			if len(fields) == 5 {
				reads = fields[3]
				for _, read := range strings.Fields(reads) {
					if n, ok := strings.CutPrefix(read, "now="); ok {
						now, err = strconv.ParseInt(n, 10, 64)
						is.NotError(t, err, line)
					}
				}
			}
			is.Equal(t, vectorReads(tree, now), reads, line)
			if got := vectorResult(t, tree, limit, now); got != fields[len(fields)-1] {
				failed++
				if failed <= 20 {
					t.Errorf("vector %v, %v under the limit %v: the engine gives %v, and the vector records %v", n+1, engine.TreeText(tree, vectorText), limit, got, fields[len(fields)-1])
				}
			}
		}
		is.Equal(t, 0, failed, "vectors whose meaning changed")
		// Each value of the enumerations has vectors.
		for number, name := range s4qlpb.Operator_name {
			is.Equal(t, number != 0, operators[s4qlpb.Operator(number)], name)
		}
		for number, name := range s4qlpb.Function_name {
			is.Equal(t, number != 0, functions[s4qlpb.Function(number)], name)
		}
	})

	t.Run("should hold no line longer than 64 KiB and be at most 4 MiB", func(t *testing.T) {
		b, err := os.ReadFile(vectorsFile)
		is.NotError(t, err)
		is.Equal(t, "", vectorsTooLarge(string(b)))
	})

	t.Run("should find a drawn line longer than 64 KiB and a file larger than 4 MiB too large", func(t *testing.T) {
		// hex of 40,000 bytes of randomblob writes a value of 80,000 bytes.
		long := vectorLine(t, vector{limit: vDefaultLimit, typ: "text", tree: vCall(vHex, vCall(vRandomblob, vLiteral(int64(40_000))))})
		is.True(t, len(long) > vectorsLineBound, fmt.Sprint(len(long), " bytes"))
		is.True(t, strings.HasPrefix(vectorsTooLarge("# a header\n"+long+"\n"), "line 2 of "+vectorsFile+" has "))
		// At the bounds, and a byte over them.
		is.Equal(t, "", vectorsTooLarge("# a header\n"+long[:vectorsLineBound]+"\n"))
		is.True(t, strings.HasPrefix(vectorsTooLarge("# a header\n"+long[:vectorsLineBound+1]+"\n"), "line 2 of "+vectorsFile+" has 65537 bytes"))
		short := "1000000000\ttext\t1a0e0803120a0a081a06254a254a2551\tnow=0\tnull\n"
		file := strings.Repeat(short, vectorsFileBound/len(short))
		file += strings.Repeat("#", vectorsFileBound-len(file)-1) + "\n"
		is.Equal(t, vectorsFileBound, len(file))
		is.Equal(t, "", vectorsTooLarge(file))
		is.True(t, strings.HasPrefix(vectorsTooLarge(file+"\n"), vectorsFile+" has 4194305 bytes"))
	})
}

// TestDefault_vectorsOfSQLite draws the vectors of [vectorSections], checks the result that the
// engine computes for each against SQLite, as [vectorOfSQLite] says, and compares them with
// [vectorsFile], which must be exactly what they draw. With -vectors it writes the file again, which
// it refuses where a line that the file holds would change or go: a section is only added at the end.
// With -vectors-redefine a line may change its value, never its tree.
func TestDefault_vectorsOfSQLite(t *testing.T) {
	oracles := map[int]*oracle{}
	unlimited := newOracle(t)
	walk := func(src string, args []any) ([]string, error) {
		a := unlimited.run(t, src, args...)
		if a.err != "" {
			return nil, errors.New(a.err)
		}
		return a.rows, nil
	}
	lines := []string{vectorsHeader}
	counts := map[string]int{}
	for _, s := range vectorSections {
		lines = append(lines, "#\n", "# "+s.name+"\n")
		for _, v := range s.vectors() {
			o, ok := oracles[v.limit]
			if !ok {
				o = newOracleLimited(t, v.limit)
				oracles[v.limit] = o
			}
			o.setClock(vInstant(v.now))
			unlimited.setClock(vInstant(v.now))
			line := vectorLine(t, v)
			result := line[strings.LastIndex(line, "\t")+1:]
			if why := vectorOfSQLite(t, v, result, o, walk); why != "" {
				t.Errorf("%v under the limit %v: the engine gives %v, and %v", engine.TreeText(v.tree, vectorText), v.limit, result, why)
			}
			counts[strings.Fields(result)[0]+" "+v.typ]++
			lines = append(lines, line+"\n")
		}
	}
	t.Log("vectors by their result and the type of their tree:", counts)
	if t.Failed() {
		return
	}
	want := strings.Join(lines, "")
	if why := vectorsTooLarge(want); why != "" {
		t.Fatal(why)
	}
	if !*writeVectors {
		all, _ := vectorLines(t, vectorsFile)
		is.True(t, strings.Join(all, "") == want, vectorsFile+" is not what the sections draw: write it again with -vectors, which only adds lines")
		return
	}
	// The vectors before stay, each as it is and in its place, and new sections follow them. Only the
	// first writing of the file finds none.
	var before []string
	if _, err := os.Stat(vectorsFile); err == nil {
		_, before = vectorLines(t, vectorsFile)
	}
	after := strings.Split(strings.TrimSuffix(want, "\n"), "\n")
	after = slices.DeleteFunc(after, func(line string) bool { return strings.HasPrefix(line, "#") })
	for i, line := range before {
		if *redefineVectors && i < len(after) && after[i] != line && after[i][:strings.LastIndex(after[i], "\t")] == line[:strings.LastIndex(line, "\t")] {
			t.Logf("vector %v gives %v, and gave %v", i+1, after[i][strings.LastIndex(after[i], "\t")+1:], line[strings.LastIndex(line, "\t")+1:])
			continue
		}
		if i >= len(after) || after[i] != line {
			t.Fatalf("vector %v of %v would change or go, %q: a stored meaning never changes", i+1, vectorsFile, line)
		}
	}
	is.NotError(t, os.WriteFile(vectorsFile, []byte(want), 0o644))
}

var (
	defaultSeed  = flag.Uint64("defaultseed", 0, "first seed of TestDifferential_defaults, in place of its own seeds; it then checks no count")
	defaultSeeds = flag.Int("defaultseeds", 400, "seeds of TestDifferential_defaults, a tenth under -short, the race detector, or the address sanitizer")
)

// dnode is a node of the text of a default that [defaultGenerator] writes: a literal, of the kind
// "integer", "real", "text", or "blob", with its text, or an operator or a function, of the kind
// "neg", "+", "-", "*", "/", "||", "lower", "hex", "strftime", or "randomblob", of its operands.
type dnode struct {
	kind  string
	src   string
	zero  bool
	kids  []*dnode
	paren bool
}

// precedence of the node as an operand, by SQLite's grammar: a literal and a call bind tightest.
func (n *dnode) precedence() int {
	switch n.kind {
	case "+", "-":
		return 1
	case "*", "/":
		return 2
	case "||":
		return 3
	case "neg":
		return 4
	}
	return 5
}

// text of the node in SQL, with the parentheses that its operands need, and those that it asks for.
func (n *dnode) text() string {
	switch n.kind {
	case "integer", "real", "text", "blob":
		return n.src
	case "neg":
		// The operand of a negation is an operator, which needs parentheses after the -.
		return "-(" + n.kids[0].text() + ")"
	case "lower", "hex", "strftime", "randomblob":
		return n.kind + "(" + n.kids[0].text() + ")"
	}
	l, r := n.kids[0], n.kids[1]
	ls, rs := l.text(), r.text()
	if l.precedence() < n.precedence() || l.paren && l.precedence() < 5 {
		ls = "(" + ls + ")"
	}
	if r.precedence() <= n.precedence() || r.paren && r.precedence() < 5 {
		rs = "(" + rs + ")"
	}
	return ls + " " + n.kind + " " + rs
}

// calls reports whether the node or one below it is a call of the function f.
func (n *dnode) calls(f string) bool {
	return n.kind == f || slices.ContainsFunc(n.kids, func(k *dnode) bool { return k.calls(f) })
}

// defaultGenerator writes the defaults and the statements of [TestDifferential_defaults] from its
// random numbers. With long, it writes texts long enough for a length limit of
// [stmttest.LengthLimit] now and then.
type defaultGenerator struct {
	r    *rand.Rand
	long bool
}

// Edges of the literals of a default, beside those of [stmttest.ValueOf]: the integers at the limits
// of 64 bits and of their products, the reals at the edges of finite and of 2⁶³, and texts with
// letters outside ASCII, in both cases.
var (
	defaultIntegers = []int64{math.MinInt64, math.MinInt64 + 1, -3037000500, -1, 1, 2, 3037000499, 3037000500, 4611686018427387904, math.MaxInt64 - 1, math.MaxInt64}
	defaultReals    = []string{"1e308", "1.7976931348623157e308", "5e-324", "0.5", ".5", "5.", "1E2", "9223372036854775808.0", "9007199254740993.0", "0.1"}
	defaultTexts    = []string{"", "AbC", "ÆØÅ", "ß", "İ", "ǅ", "Σσς", "日本語", "it's", "x'00'", "--", "/*"}
)

// literal of the type, which is not NULL.
func (g *defaultGenerator) literal(typ string) *dnode {
	r := g.r
	var v stmt.Value
	switch typ {
	case "integer":
		switch r.IntN(3) {
		case 0:
			v = stmt.Integer(defaultIntegers[r.IntN(len(defaultIntegers))])
		case 1:
			v = stmttest.ValueOf(r, stmt.TypeInteger)
		default:
			v = stmt.Integer(r.IntN(2000) - 1000)
		}
	case "real":
		if r.IntN(3) == 0 {
			src := defaultReals[r.IntN(len(defaultReals))]
			if r.IntN(4) == 0 {
				src = "-" + src
			}
			return &dnode{kind: "real", src: src}
		}
		v = stmttest.ValueOf(r, stmt.TypeReal)
	case "text":
		v = stmt.Text(defaultTexts[r.IntN(len(defaultTexts))])
		switch {
		case g.long && r.IntN(4) == 0:
			v = stmt.Text(strings.Repeat("Ab", 25+r.IntN(100)))
		case r.IntN(2) == 0:
			v = stmttest.ValueOf(r, stmt.TypeText)
		}
	case "blob":
		v = stmttest.ValueOf(r, stmt.TypeBlob)
	}
	src, value := stmttest.Literal(r, v)
	zero := false
	switch value := value.(type) {
	case stmt.Integer:
		zero = value == 0
	case stmt.Real:
		zero = value == 0
	}
	return &dnode{kind: typ, src: src, zero: zero}
}

// strftime of a format: goqite's, specifiers alone and together, no specifier, or one that gives NULL,
// of an unknown specifier or a % at the end; || of two, lower of one, which may turn a specifier into
// one that gives NULL, or any text; and with long, now and then %Y over and over, whose text is at
// the length limit, one below, or above it.
func (g *defaultGenerator) strftime(depth int) *dnode {
	r := g.r
	formats := []string{"%Y-%m-%dT%H:%M:%fZ", "%Y", "%s", "%J", "%f", "%j %H:%M", "%G-W%V-%u", "%e|%k|%l|%I|%p|%P", "%%", "",
		"no specifier", "%Q", "%", "%Y %E", "%y"}
	format := func() *dnode {
		src, _ := stmttest.Literal(r, stmt.Text(formats[r.IntN(len(formats))]))
		return &dnode{kind: "text", src: src}
	}
	var f *dnode
	switch r.IntN(6) {
	case 0:
		f = &dnode{kind: "||", kids: []*dnode{format(), format()}}
	case 1:
		f = &dnode{kind: "lower", kids: []*dnode{format()}}
	case 2:
		f = g.expression("text", depth-1)
	default:
		f = format()
	}
	if g.long && r.IntN(6) == 0 {
		src, _ := stmttest.Literal(r, stmt.Text(strings.Repeat("%Y", stmttest.LengthLimit/4-2+r.IntN(4))))
		f = &dnode{kind: "text", src: src}
	}
	return &dnode{kind: "strftime", kids: []*dnode{f}}
}

// randomblob of a length: small, of arithmetic, below 1 from arithmetic, which the evaluator refuses
// and SQLite gives a byte for, the overflow of arithmetic, and with long, now and then at the length
// limit, one below, or above it. A length is never one that SQLite would allocate a large blob for
// in the walk, which runs without the limit.
func (g *defaultGenerator) randomblob() *dnode {
	r := g.r
	integer := func(n int64) *dnode { return &dnode{kind: "integer", src: fmt.Sprint(n), zero: n == 0} }
	var length *dnode
	switch r.IntN(10) {
	case 0:
		a := int64(r.IntN(4))
		length = &dnode{kind: "-", kids: []*dnode{integer(a), integer(a + int64(r.IntN(4)))}}
	case 1:
		length = &dnode{kind: "+", kids: []*dnode{integer(math.MaxInt64), integer(1 + int64(r.IntN(3)))}}
	case 2:
		length = &dnode{kind: "*", kids: []*dnode{integer(1 + int64(r.IntN(6))), integer(1 + int64(r.IntN(6)))}}
	case 3, 4:
		if g.long {
			length = integer(int64(stmttest.LengthLimit - 1 + r.IntN(3)))
			if r.IntN(2) == 0 {
				length = integer(int64(stmttest.LengthLimit/2 - 1 + r.IntN(3)))
			}
			break
		}
		fallthrough
	default:
		length = integer([]int64{1, 2, 4, 8, 16, 16, 32, 40}[r.IntN(8)])
	}
	return &dnode{kind: "randomblob", kids: []*dnode{length}}
}

// expression of the type, at most depth deep, of the grammar of a default: arithmetic of integers,
// and of reals with integers among them, ||, lower, hex, and strftime of texts and of blobs, and
// randomblob, as [defaultGenerator.strftime] and [defaultGenerator.randomblob] write them. A divisor
// is never a literal zero, which the statement pass refuses, and is now and then a difference that is
// zero.
func (g *defaultGenerator) expression(typ string, depth int) *dnode {
	r := g.r
	if typ == "blob" && depth > 1 && r.IntN(2) == 0 {
		return g.randomblob()
	}
	if depth <= 1 || r.IntN(5) == 0 || typ == "blob" {
		return g.literal(typ)
	}
	paren := r.IntN(3) == 0
	switch typ {
	case "integer", "real":
		if r.IntN(6) == 0 {
			// A - before a number is the number, and before a second sign or before parentheses around a
			// number the statement pass refuses it.
			x := g.expression(typ, depth-1)
			if x.kids == nil {
				return x
			}
			return &dnode{kind: "neg", kids: []*dnode{x}, paren: paren}
		}
		left, right := typ, typ
		if typ == "real" {
			switch r.IntN(4) {
			case 0:
				left = "integer"
			case 1:
				right = "integer"
			}
		}
		op := []string{"+", "-", "*", "/"}[r.IntN(4)]
		n := &dnode{kind: op, kids: []*dnode{g.expression(left, depth-1), g.expression(right, depth-1)}, paren: paren}
		if op == "/" && (n.kids[1].zero || r.IntN(8) == 0) {
			x := g.literal(right)
			n.kids[1] = &dnode{kind: "-", kids: []*dnode{x, x}, paren: true}
		}
		return n
	}
	switch r.IntN(5) {
	case 0:
		return &dnode{kind: "lower", kids: []*dnode{g.expression("text", depth-1)}}
	case 1:
		of := "text"
		if r.IntN(2) == 0 {
			of = "blob"
		}
		return &dnode{kind: "hex", kids: []*dnode{g.expression(of, depth-1)}}
	case 2:
		return g.strftime(depth)
	}
	switch {
	case g.long && r.IntN(8) == 0:
		// Eight times the bytes of a text around an eighth of the length limit, at its edge: a default
		// that is short in the cache, and too long now and then.
		src, _ := stmttest.Literal(r, stmt.Text(strings.Repeat("a", stmttest.LengthLimit/8-8+r.IntN(16))))
		n := &dnode{kind: "text", src: src}
		for range 3 {
			n = &dnode{kind: "hex", kids: []*dnode{n}}
		}
		return n
	case g.long && r.IntN(3) == 0:
		return &dnode{kind: "hex", kids: []*dnode{g.expression("text", depth-1)}}
	}
	return &dnode{kind: "||", kids: []*dnode{g.expression("text", depth-1), g.expression("text", depth-1)}, paren: paren}
}

// dcolumn of the table of [TestDifferential_defaults].
type dcolumn struct {
	name, typ, decl string
	notNull, key    bool
	// dflt is the default, or nil for none, and literal reports whether it is written without
	// parentheses, and null whether it is DEFAULT NULL.
	dflt          *dnode
	literal, null bool
}

// table of 2 to 5 columns of every type, one of them the key, each with a default that is an
// expression, a literal, NULL, or none, and the create table that makes it.
func (g *defaultGenerator) table() ([]*dcolumn, string) {
	r := g.r
	decls := map[string][]string{"integer": {"int", "integer"}, "real": {"real"}, "text": {"text"}, "blob": {"blob"}}
	types := []string{"integer", "real", "text", "blob"}
	n := 2 + r.IntN(4)
	key := r.IntN(n)
	var columns []*dcolumn
	var defs []string
	for k := range n {
		c := &dcolumn{name: fmt.Sprint("c", k), typ: types[r.IntN(4)], key: k == key, notNull: r.IntN(3) == 0}
		if c.key {
			c.typ = types[r.IntN(3)]
		}
		c.decl = decls[c.typ][r.IntN(len(decls[c.typ]))]
		switch r.IntN(10) {
		case 0:
		case 1:
			if !c.key && !c.notNull && r.IntN(2) == 0 {
				c.null = true
			} else {
				c.dflt, c.literal = g.literal(c.typ), true
			}
		default:
			c.dflt = g.expression(c.typ, 2+r.IntN(7))
		}
		if c.typ == "real" && c.dflt != nil && c.dflt.kind == "real" && c.dflt.zero {
			// A table is refused for -0.0, also in parentheses.
			c.dflt = &dnode{kind: "real", src: "0.0", zero: true}
		}
		def := c.name + " " + c.decl
		if c.key {
			def += " primary key"
		}
		if c.notNull {
			def += " not null"
		}
		switch {
		case c.null:
			def += " default null"
		case c.literal:
			def += " default " + c.dflt.src
		case c.dflt != nil:
			def += " default (" + c.dflt.text() + ")"
		}
		columns = append(columns, c)
		defs = append(defs, def)
	}
	return columns, "create table t (" + strings.Join(defs, ", ") + ") strict, without rowid"
}

// dinsert is an insert that [defaultGenerator.insert] writes.
type dinsert struct {
	call stmttest.Call
	// computed are the types of the defaults that are expressions of the columns that it leaves out,
	// and calls the functions strftime and randomblob that they call.
	computed, calls []string
	// key is the argument of the key that it gives, or nil.
	key any
	// excluded reports whether it is an upsert with DO UPDATE that sets a column whose default it
	// computes to excluded of it.
	excluded bool
}

// insert into the table of the columns: each column left out, given, or given NULL, a key given from
// keys, a new one or one that the table may hold; now and then an upsert with DO NOTHING or with DO
// UPDATE that sets columns to excluded ones; and now and then RETURNING.
func (g *defaultGenerator) insert(columns []*dcolumn, keys *int) dinsert {
	r := g.r
	var d dinsert
	var names, values []string
	var out []*dcolumn
	var key *dcolumn
	for _, c := range columns {
		if c.key {
			key = c
		}
		how := r.IntN(3)
		switch {
		case c.key && c.dflt == nil && !c.null:
			how = 1
		case how == 2 && (c.key || c.notNull) && r.IntN(4) > 0:
			// NULL for a column that does not take it, now and then.
			how = r.IntN(2)
		}
		switch how {
		case 0:
			out = append(out, c)
			continue
		case 2:
			names, values = append(names, c.name), append(values, "null")
			continue
		}
		names = append(names, c.name)
		var v stmt.Value
		if c.key {
			k := *keys
			if r.IntN(4) > 0 {
				*keys++
				k = *keys
			} else {
				k = r.IntN(k + 1)
			}
			v = map[string]stmt.Value{"integer": stmt.Integer(k), "real": stmt.Real(float64(k) + 0.5), "text": stmt.Text(fmt.Sprint("k", k))}[c.typ]
			d.key = stmttest.Argument(v)
		} else {
			v = stmttest.ValueOf(r, map[string]stmt.Type{"integer": stmt.TypeInteger, "real": stmt.TypeReal, "text": stmt.TypeText, "blob": stmt.TypeBlob}[c.typ])
		}
		if r.IntN(3) == 0 {
			values, d.call.Args = append(values, "?"), append(d.call.Args, stmttest.Argument(v))
			continue
		}
		src, _ := stmttest.Literal(r, v)
		values = append(values, src)
	}
	if len(names) == 0 {
		// An insert names a column at least, so the last one that is not the key is given NULL.
		c := columns[len(columns)-1]
		if c.key {
			c = columns[0]
		}
		names, values = []string{c.name}, []string{"null"}
		out = slices.DeleteFunc(out, func(o *dcolumn) bool { return o == c })
	}
	computes := func(c *dcolumn) bool {
		return slices.Contains(out, c) && c.dflt != nil && !c.literal && c.dflt.kids != nil
	}
	for _, c := range out {
		if computes(c) {
			d.computed = append(d.computed, c.typ)
			for _, f := range []string{"strftime", "randomblob"} {
				if c.dflt.calls(f) && !slices.Contains(d.calls, f) {
					d.calls = append(d.calls, f)
				}
			}
		}
	}
	src := "insert into t (" + strings.Join(names, ", ") + ") values (" + strings.Join(values, ", ") + ")"
	switch r.IntN(5) {
	case 0:
		src += " on conflict (" + key.name + ") do nothing"
	case 1, 2:
		var set []string
		for _, c := range columns {
			if c.key || len(set) > 0 && r.IntN(2) == 0 {
				continue
			}
			// The column, excluded of it, or arithmetic or || of excluded of it and an expression of its
			// type, which may fail, after the defaults of the row.
			value := "excluded." + c.name
			switch {
			case c.typ == "blob" || r.IntN(3) > 0:
				d.excluded = d.excluded || computes(c)
			case r.IntN(2) == 0:
				value = g.expression(c.typ, 3).text()
			default:
				op := "||"
				if c.typ != "text" {
					op = []string{"+", "-", "*", "/"}[r.IntN(4)]
				}
				n := &dnode{kind: op, kids: []*dnode{{kind: c.typ, src: value}, g.expression(c.typ, 3)}}
				if n.kids[1].zero {
					n.kids[1] = &dnode{kind: "-", kids: []*dnode{n.kids[1], n.kids[1]}}
				}
				value = n.text()
			}
			set = append(set, c.name+" = "+value)
		}
		if len(set) > 0 {
			src += " on conflict (" + key.name + ") do update set " + strings.Join(set, ", ")
		}
	}
	d.call.Query = r.IntN(2) == 0
	if d.call.Query {
		src += " returning *"
	}
	d.call.Src, d.call.Supported = src, true
	return d
}

// differentialDefaults runs the statements that [defaultGenerator] writes from the seed on the pair
// of the engine and SQLite, as [pair.step] judges them, and gives the first failure, with the
// statements before it, or "": a create table, eight inserts, a restart of the instance on its
// cache, four inserts, a replay of the log into an empty cache, and four inserts, with the state of
// the instance compared with SQLite's after each restart and at the end, and that of the pair's
// other instance at the end. A create table that fails is drawn again, up to three times. A seed
// that is odd runs under the length limit [stmttest.LengthLimit], with long texts. It counts in the
// tally y, under "reached: ", each default that is an expression of a create table that succeeds,
// by its type and its column, and each insert that computes one, by its outcome and the types of
// the defaults, by its kind, by the restart before it, and an upsert that sets a column to excluded
// of a default that it computes on a row that exists.
func differentialDefaults(t *testing.T, seed uint64, y tally) string {
	t.Helper()
	return differentialDefaultsSeen(t, seed, y, nil)
}

func differentialDefaultsSeen(t *testing.T, seed uint64, y tally, see func(string)) string {
	t.Helper()
	g := &defaultGenerator{r: rand.New(rand.NewPCG(seed, 0xdef))}
	limit := 0
	if seed%2 == 1 {
		limit, g.long = stmttest.LengthLimit, true
	}
	i := newInstanceBuffered(t, generatedOptions(), limit, seed)
	defer i.close()
	p := newPair(t, i, y)
	defer p.other.close()
	var log []string
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("seed %v, after\n%v\n%v", seed, strings.Join(log, "\n"), fmt.Sprintf(format, args...))
	}
	var columns []*dcolumn
	for range 3 {
		var create string
		columns, create = g.table()
		if see != nil {
			see(create)
		}
		log = append(log, create)
		if _, err := stmt.Check(create); err != nil {
			return fail("the statement pass refuses the create table: %v", err)
		}
		if failure := p.step(stmttest.Call{Src: create, Supported: true}); failure != "" {
			return fail("%v", failure)
		}
		if p.last.err == "" {
			break
		}
		p.count("create table that fails: " + messageKind(p.last.err))
	}
	if p.last.err != "" {
		return ""
	}
	for _, c := range columns {
		if c.dflt != nil && !c.literal && c.dflt.kids != nil {
			where := map[bool]string{true: "the key", false: map[bool]string{true: "a column that does not take NULL", false: "a column that takes NULL"}[c.notNull]}[c.key]
			p.count(fmt.Sprintf("create table with a default expression of %v on %v", c.typ, where))
			for _, f := range []string{"strftime", "randomblob"} {
				if c.dflt.calls(f) {
					p.count(fmt.Sprintf("create table with a default expression that calls %v on %v", f, where))
				}
			}
		}
	}
	var key string
	for _, c := range columns {
		if c.key {
			key = c.name
		}
	}
	keys := 0
	for round, inserts := range []int{8, 4, 4} {
		after := ""
		if round > 0 {
			empty := round == 2
			after = map[bool]string{false: " after a restart on the cache", true: " after a replay into an empty cache"}[empty]
			log = append(log, fmt.Sprint("-- restart, with an empty cache: ", empty))
			i.restart(empty, generatedOptions())
			if got, want := i.state(), p.o.state(t); got != want {
				return fail("after the restart the engine holds\n%v\nand SQLite\n%v", got, want)
			}
		}
		for range inserts {
			d := g.insert(columns, &keys)
			if see != nil {
				see(d.call.Src)
			}
			log = append(log, fmt.Sprintf("%v -- with %#v", d.call.Src, d.call.Args))
			exists := false
			if d.excluded && d.key != nil {
				exists = slices.Equal(p.o.run(t, "select count(*) from t where "+key+" = ?", d.key).rows, []string{"1"})
			}
			if failure := p.step(d.call); failure != "" {
				return fail("%v", failure)
			}
			if len(d.computed) == 0 {
				continue
			}
			outcome := "ok"
			switch got := p.last; {
			case got.dflt != nil:
				outcome = "evaluation error"
				p.count("insert whose default expression fails: " + strings.TrimPrefix(got.dflt.Err.Kind.Error(), "s4ql: "))
			case got.err != "":
				outcome = "fails with " + messageKind(got.err)
			}
			kind := "insert"
			switch s, _ := stmt.Check(d.call.Src); {
			case s.(*stmt.Insert).Conflict.Action == stmt.DoUpdate:
				kind = "upsert with DO UPDATE"
			case s.(*stmt.Insert).Conflict.Present():
				kind = "upsert with DO NOTHING"
			}
			if d.call.Query {
				kind += " and RETURNING"
			}
			// An evaluation error is counted by the type of the column whose default fails, and every other
			// outcome by the type of each default that the insert computes.
			types := d.computed
			if p.last.dflt != nil {
				at := slices.IndexFunc(columns, func(c *dcolumn) bool { return c.name == p.last.dflt.Column })
				types = []string{columns[at].typ}
			}
			slices.Sort(types)
			for _, typ := range slices.Compact(types) {
				p.count(fmt.Sprintf("insert that computes a default expression of %v: %v", typ, outcome))
			}
			for _, f := range d.calls {
				p.count(fmt.Sprintf("insert that computes a default expression that calls %v: %v", f, outcome))
			}
			p.count(fmt.Sprintf("%v that computes a default expression: %v", kind, outcome))
			if after != "" {
				p.count(fmt.Sprintf("insert that computes a default expression%v: %v", after, outcome))
			}
			if exists {
				p.count("upsert with DO UPDATE that sets a column to excluded of a default expression on a row that exists: " + outcome)
			}
		}
	}
	want := p.o.state(t)
	if got := i.state(); got != want {
		return fail("at the end the engine holds\n%v\nand SQLite\n%v", got, want)
	}
	if got := p.other.state(); got != want {
		return fail("at the end the other engine holds\n%v\nand SQLite\n%v", got, want)
	}
	return ""
}

// TestDifferential_defaults runs tables with random defaults of the grammar of a default, and
// inserts into them that compute the defaults, on the engine and on SQLite, as
// [differentialDefaults] says, for each of -defaultseeds seeds. The pair compares every answer with
// SQLite's, and judges an insert whose default fails by [pair.checkDefault]: from SQLite's results
// for the operators of the default, apart from the engine's evaluator.
//
// What the run reaches with the default flags is in testdata/reached/TestDifferential_defaults, by the
// length limit, as for [TestDifferential]: each kind at least a third as often as when the counts were
// written, the excuses exactly, and the totals at least the numbers of the kinds, which are written by
// hand. After a change of the generator, S4QL_RECOUNT=1 writes the counts again. With more
// -defaultseeds, the run checks the least numbers alone. With -defaultseed, the run replays -defaultseeds seeds from that one, and checks no count.
//
// The generated workload of stmttest, which [TestDifferential] runs, writes defaults too, in
// sequences beside every other statement, but of a few nodes each, of literals that its rules
// can judge alone. This test writes the grammar's deeper trees, its literals at the edges of their
// types, its formats of strftime near the length limit, and its restarts on a cache of such
// defaults, which the workload does not.
func TestDifferential_defaults(t *testing.T) {
	replayed := flagSet("defaultseed")
	n := *defaultSeeds
	if slow() && !replayed {
		n /= 10
	}
	runs := map[string]tally{}
	for _, name := range defaultsRuns {
		runs[name] = tally{}
	}
	var seqs []sequenceRun
	for s := range uint64(n) {
		s += *defaultSeed
		seqs = append(seqs, sequenceRun{run: defaultsRuns[s%2], seed: s})
	}
	runSequences(t, seqs, runs, differentialDefaults)
	for name, y := range runs {
		var lines []string
		for kind, count := range y {
			lines = append(lines, fmt.Sprintf("%v\t%v", count, kind))
		}
		slices.Sort(lines)
		t.Logf("%v:\n%v", name, strings.Join(lines, "\n"))
	}
	if t.Failed() {
		return
	}
	if !slow() && !replayed && n >= flagDefault("defaultseeds") {
		checkReached(t, defaultsRuns, runs, !atDefault("defaultseeds"))
	} else {
		noRecount(t)
	}
}

// defaultsRuns are the runs of [TestDifferential_defaults], of the even seeds and of the odd ones, by
// the length limit.
var defaultsRuns = []string{"default-limit", "lowered-limit"}

// computedOutcome of the answer got of the engine: "ok", the kind of an evaluation error of a default or of an expression,
// "a value of another type" for a refusal of the rule of exact types, as [typeRefusal] reads it from
// the call c, or the error.
func computedOutcome(c stmttest.Call, got answer) string {
	switch {
	case got.err == "":
		return "ok"
	case got.dflt != nil:
		return "evaluation error: " + strings.TrimPrefix(got.dflt.Err.Kind.Error(), "s4ql: ")
	case got.eval != nil:
		return "evaluation error: " + strings.TrimPrefix(got.eval.Kind.Error(), "s4ql: ")
	case got.err == "not supported" && typeRefusal(c.Src, got.message):
		return "a value of another type"
	}
	return "fails with " + messageKind(got.err)
}

// callsFunction reports whether the expression e calls the function f, at its root or in an operand.
func callsFunction(e stmt.Expression, f stmt.Function) bool {
	return e.Kind == stmt.ExprCall && e.Function == f || slices.ContainsFunc(e.Operands, func(o stmt.Expression) bool { return callsFunction(o, f) })
}

// reachComputed counts in the tally what the call c of the statement s, whose answer of the engine is
// got, reaches of a default that is an expression, on the database of SQLite before the call. For a
// create table that succeeds, each such default by where it is (on the key, on a column that does
// not take NULL, or on one that takes it) and by what it computes (arithmetic, a concatenation, and
// each function that it calls). For an insert that leaves out a column whose default is an
// expression, by SQLite's table, the outcome, as [computedOutcome] names it: of the insert, the
// upsert with DO NOTHING, or the upsert with DO UPDATE, and with RETURNING; by each function that a
// default that it computes calls, strftime and randomblob; of the default of the key; in a write
// transaction and in a read-only one; and an insert that fails with `NOT NULL constraint failed`
// where such a default of a column that does not take NULL gives NULL in SQLite.
func (p *pair) reachComputed(c stmttest.Call, s stmt.Statement, got answer) {
	t, o := p.t, p.o
	t.Helper()
	switch s := s.(type) {
	case *stmt.CreateTable:
		if got.err != "" {
			return
		}
		for _, col := range s.Columns {
			e := col.Default.Expression
			if !e.Present() {
				continue
			}
			where := map[bool]string{true: "the key", false: map[bool]string{true: "a column that does not take NULL", false: "a column that takes NULL"}[col.NotNull]}[col.PrimaryKey]
			p.count("create table with a default expression on " + where)
			switch e.Kind {
			case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprNegate:
				p.count("create table with a default expression of arithmetic")
			case stmt.ExprConcat:
				p.count("create table with a default expression of a concatenation")
			}
			for _, f := range []stmt.Function{stmt.FuncLower, stmt.FuncHex, stmt.FuncStrftime, stmt.FuncRandomblob} {
				if callsFunction(e, f) {
					p.count("create table with a default expression that calls " + f.String())
				}
			}
		}
	case *stmt.Insert:
		if o.prepare(t, c.Src) != nil {
			return
		}
		_, columns := o.columns(t, s.Table.Value)
		positions, ok := stmttest.Positions(columns, s)
		if !ok {
			return
		}
		var computed []stmttest.TableColumn
		var es []stmt.Expression
		for at, col := range columns {
			if slices.Contains(positions, at) {
				continue
			}
			if e, ok := stmttest.DefaultExpression(col.Type, col.Default); ok {
				computed, es = append(computed, col), append(es, e)
			}
		}
		if computed == nil {
			return
		}
		outcome := computedOutcome(c, got)
		if got.dflt == nil && got.eval != nil {
			// Not a default's error, such as one of DO UPDATE, which counts apart.
			outcome = "evaluation error of another expression: " + strings.TrimPrefix(got.eval.Kind.Error(), "s4ql: ")
		}
		kind := "insert"
		switch {
		case s.Conflict.Action == stmt.DoUpdate:
			kind = "upsert with DO UPDATE"
		case s.Conflict.Present():
			kind = "upsert with DO NOTHING"
		}
		p.count(kind + " that computes a default expression: " + outcome)
		if c.Query {
			p.count("insert through Query that computes a default expression: " + outcome)
		}
		for _, f := range []stmt.Function{stmt.FuncStrftime, stmt.FuncRandomblob} {
			if slices.ContainsFunc(es, func(e stmt.Expression) bool { return callsFunction(e, f) }) {
				p.count("insert that computes a default expression that calls " + f.String() + ": " + outcome)
			}
		}
		if slices.ContainsFunc(computed, func(col stmttest.TableColumn) bool { return col.PrimaryKey }) {
			p.count("insert that computes the default expression of the key: " + outcome)
		}
		if p.inTx {
			p.count("insert that computes a default expression in a " + map[bool]string{true: "read-only", false: "write"}[p.readOnly] + " transaction: " + outcome)
		}
		if strings.Contains(got.err, "NOT NULL constraint failed") && slices.ContainsFunc(computed, func(col stmttest.TableColumn) bool {
			return !col.Nullable && slices.Equal(o.run(t, "select ("+col.Default+"\n) is null").rows, []string{"1"})
		}) {
			p.count("insert whose default expression gives NULL to a column that does not take NULL")
		}
	}
}

// reachRandom counts in the tally what the call c of the statement s, whose answer of the engine is
// got, reaches of randomblob in the SET of an update and in the WHERE of a select, an update, or a
// delete, as [stmttest.RandomSites] finds it, by the outcome, as [computedOutcome] names it: an
// update with it in SET that changed several rows, one that changed none or one, and each with it in
// WHERE that gave or changed rows and one that gave or changed none; and for a call that the engine
// does not support, a text that names random.
func (p *pair) reachRandom(c stmttest.Call, s stmt.Statement, got answer) {
	if s == nil {
		if got.err == "not supported" && strings.Contains(strings.ToLower(c.Src), "random") {
			p.count("text with random that s4ql does not support")
		}
		return
	}
	set, where := stmttest.RandomSites(s)
	if !set && !where {
		return
	}
	kind := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	outcome := computedOutcome(c, got)
	rows := p.i.changes
	_, isSelect := s.(*stmt.Select)
	if isSelect {
		rows = int64(len(got.rows))
	}
	// A select through Exec read no row, whatever it found, so it is "ok" alone.
	if outcome == "ok" && (!isSelect || c.Query) {
		outcome = map[bool]string{true: "ok, with rows", false: "ok, without a row"}[rows > 0]
	}
	if set {
		p.count("update with randomblob in SET: " + outcome)
		if got.err == "" && rows >= 2 {
			p.count("update with randomblob in SET that changes several rows")
		}
	}
	if where {
		p.count(kind + " with randomblob in WHERE: " + outcome)
	}
}
