package engine_test

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// uniqueTables holds the tables of the tests of uniqueness: u with the key k, the constraints (e) before
// it and (a, b) after it, and the unique index ux on x descending; and m with the key (b, a) and the
// constraint (c).
var uniqueTables = []string{
	"create table u (e text unique, k int primary key, a int, b int not null, x int, v int, unique (a, b)) strict, without rowid",
	"create unique index ux on u (x desc)",
	"create table m (a int, b int, c int unique, primary key (b, a)) strict, without rowid",
	"insert into u values ('p', 1, 1, 1, 10, 1), ('q', 2, 1, 2, 20, 2), ('r', 3, 2, 1, null, 3), (null, 4, null, 1, null, 4), (null, 5, null, 1, 50, 5)",
	"insert into m values (1, 1, 10), (2, 1, 20), (1, 2, null), (2, 2, null)",
}

func TestEngine_createUnique(t *testing.T) {
	t.Run("should have the constraints and the unique indexes after a replay and a restart on the same cache", func(t *testing.T) {
		d := newDuo(t, 0, uniqueTables...)
		for _, empty := range []bool{true, false} {
			d.i.restart(empty, engine.Options{})
			is.True(t, strings.Contains(d.same(), `"ux" unique ("x" desc)`))
			d.run("insert into u values ('p', 9, 9, 9, 9, 9)").is("19/2067: UNIQUE constraint failed: u.e")
			d.run("insert into u values ('z', 9, 1, 1, 9, 9)").is("19/2067: UNIQUE constraint failed: u.a, u.b")
			d.run("insert into u values ('z', 9, 9, 9, 10, 9)").is("19/2067: UNIQUE constraint failed: u.x")
			d.run("insert into u values ('z', 1, 9, 9, 9, 9)").is("19/1555: UNIQUE constraint failed: u.k")
		}
	})

	t.Run("should give SQLite's errors of the statements in its order, with their offsets", func(t *testing.T) {
		for _, test := range []struct{ src, want string }{
			{"create table t (a int primary key, unique (zz)) strict, without rowid", "1/1: no such column: zz"},
			{`create table t (a int primary key, unique (a, "z z")) strict, without rowid`, `1/1: no such column: "z z" - should this be a string literal in single-quotes?`},
			{"create table t (a int, unique (zz), primary key (yy)) strict, without rowid", "1/1: no such column: zz"},
			{"create table t (a integer, primary key (a, zz), unique (yy)) strict, without rowid", "1/1: no such column: zz"},
			{"create table t (a integer, unique (yy), primary key (a, zz)) strict, without rowid", "1/1: no such column: yy"},
			{"create table t (a integer, primary key (a), unique (yy)) strict, without rowid", "1/1: no such column: yy"},
			{"create table t (a int, primary key (yy), unique (zz)) strict, without rowid", "1/1: no such column: yy"},
			{"create table u (a int primary key, unique (zz)) strict, without rowid", "1/1: table u already exists"},
			{"create unique index i on u (zz)", "1/1: no such column: zz"},
			{"create unique index i on zz (a)", "1/1: no such table: main.zz"},
			{"create unique index ux on u (a)", "1/1: index ux already exists"},
			{"create unique index if not exists ux on u (a)", ""},
			{"create unique index u on u (a)", "1/1: there is already a table named u"},
			{"create unique index i on u (b)", "19/2067: UNIQUE constraint failed: u.b"},
			{"create unique index i on u (b, a)", ""},
			{"create unique index i on u (a, x)", ""},
			{"create unique index i on u (v desc, b)", ""},
			{"drop index ux", ""},
			{"drop index sqlite_autoindex_u_1", "1/1: index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped"},
			{"drop index SQLITE_autoindex_U_2", "1/1: index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped"},
			{"drop index if exists sqlite_autoindex_u_3", "1/1: index associated with UNIQUE or PRIMARY KEY constraint cannot be dropped"},
			{"drop index sqlite_autoindex_u_4", "1/1: no such index: sqlite_autoindex_u_4"},
			{"drop index sqlite_autoindex_u_01", "1/1: no such index: sqlite_autoindex_u_01"},
			{"drop index if exists sqlite_autoindex_u_4", ""},
			{"drop index sqlite_autoindex_zz_1", "1/1: no such index: sqlite_autoindex_zz_1"},
			{"drop index if exists sqlite_x", ""},
		} {
			t.Run(test.src, func(t *testing.T) { pin(t, uniqueTables, test.src, test.want) })
		}
	})

	t.Run("should change nothing for a unique index on rows with one value twice, and go on, also in a transaction", func(t *testing.T) {
		d := newDuo(t, 0, uniqueTables...)
		before := d.same()
		for _, inTx := range []bool{false, true} {
			if inTx {
				d.begin()
			}
			d.run("create unique index ub on u (b)").is("19/2067: UNIQUE constraint failed: u.b")
			d.run("drop index ub").is("1/1: no such index: ub")
			d.run("create index ub on u (b)").ok()
			d.run("insert into u (k, b) values (77, 1)").ok()
			d.run("delete from u where k = 77").ok()
			d.run("drop index ub").ok()
			if inTx {
				d.end(true)
			}
			is.Equal(t, before, d.same())
		}
		d.i.restart(true, engine.Options{})
		is.Equal(t, before, d.same())
	})
}

func TestEngine_insertUnique(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"insert into u values ('p', 1, 1, 1, 10, 1)", "19/2067: UNIQUE constraint failed: u.x"},
		{"insert into u values ('p', 1, 1, 1, 11, 1)", "19/2067: UNIQUE constraint failed: u.a, u.b"},
		{"insert into u values ('p', 1, 1, 9, 11, 1)", "19/1555: UNIQUE constraint failed: u.k"},
		{"insert into u values ('p', 9, 1, 9, 11, 1)", "19/2067: UNIQUE constraint failed: u.e"},
		{"insert into u values (null, 9, null, 1, null, 1)", ""},
		{"insert into u values (null, 9, 1, null, null, 1)", "19/1299: NOT NULL constraint failed: u.b"},
		{"insert into u values ('s', 9, 2, 2, 30, 1), ('t', 10, 2, 3, 30, 2)", "19/2067: UNIQUE constraint failed: u.x"},
		{"insert into u values ('s', 9, 2, 2, null, 1), ('t', 10, 2, 3, null, 2), (lower('S'), 11, 5, 5, 5, 5)", "19/2067: UNIQUE constraint failed: u.e"},
		{"insert into u values (lower('S'), 9, 2, 1 + 1, null, 1), ('t', 10, 1 + 1, 2, null, 2)", "19/2067: UNIQUE constraint failed: u.a, u.b"},
		{"insert into u (k, b, e) values (9, 1, 'P')", ""},
		{"insert into m values (3, 3, 10)", "19/2067: UNIQUE constraint failed: m.c"},
		{"insert into m values (1, 1, 10)", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into m values (1, 1, 11)", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into m values (3, 3, null), (4, 3, null)", ""},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) { uniqueStep(t, c.src, c.want) })
	}
}

// uniqueStep runs src on [uniqueTables], on the engine and on SQLite, alone and with RETURNING, requires
// that both give want, and that a replay gives the rows that both hold.
func uniqueStep(t *testing.T, src, want string) {
	t.Helper()
	d := newDuo(t, 0, uniqueTables...)
	d.run(src).is(want)
	state := d.same()
	d.i.restart(true, engine.Options{})
	is.Equal(t, state, d.i.state(), "after a replay")

	d = newDuo(t, 0, uniqueTables...)
	returning := src + " returning *, k + 1"
	if strings.Contains(src, " m ") {
		returning = src + " returning *, a + 1"
	}
	is.Equal(t, d.o.runAsWritten(t, returning).String(), d.i.queryValues(returning, nil).String(), returning)
	d.same()
}

func TestEngine_uniqueLength(t *testing.T) {
	t.Run("should give the error of a unique column or that of a record too long, whichever SQLite comes to first", func(t *testing.T) {
		const rows = "insert into t values (1, 1, null), (2, 2, null)"
		for _, create := range []string{
			"create table t (k int primary key, u int unique, b blob) strict, without rowid",
			"create table t (k int, u int unique, b blob, primary key (k)) strict, without rowid",
			"create table t (k integer primary key, u int unique, b blob) strict, without rowid",
		} {
			d := newDuo(t, 1000, create, rows)
			for _, src := range []string{
				"insert into t values (3, 1, ?)", "insert into t values (3, 4, ?)", "insert into t values (1, 1, ?)", "insert into t values (1, 4, ?)",
				"insert into t values (3, 1, ?) on conflict do nothing", "insert into t values (1, 4, ?) on conflict do nothing", "insert into t values (3, 1, ?) on conflict (k) do nothing",
				"insert into t values (3, 1, ?) on conflict (u) do nothing", "insert into t values (3, 1, ?) on conflict (u) do update set b = null", "insert into t values (1, 4, ?) on conflict (k) do update set b = null",
				"insert into t values (3, 1, ?) on conflict (k) do update set b = null", "insert into t values (3, 4, null), (4, 1, ?)", "insert into t values (3, 4, null), (4, 5, ?)",
				"update t set u = 1, b = ? where k = 2", "update t set u = 4, b = ? where k = 2", "update t set k = 1, b = ? where k = 2", "update t set k = 1, u = 1, b = ? where k = 2",
				"update t set k = 5, u = 1, b = ? where k = 2",
			} {
				is.True(t, d.run(src, make([]byte, 997)).got.err != "not supported", src)
				d.same()
			}
		}
	})
}

func TestEngine_updateUnique(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"update u set x = 10 where k = 1", ""},
		{"update u set x = x, e = e, a = a, b = b", ""},
		{"update u set x = 20 where k = 1", "19/2067: UNIQUE constraint failed: u.x"},
		{"update u set x = null", ""},
		{"update u set x = 7 where k > 3", "19/2067: UNIQUE constraint failed: u.x"},
		{"update u set x = x - 10", ""},
		{"update u set a = 3 - a where k < 3", "19/2067: UNIQUE constraint failed: u.a, u.b"},
		{"update u set b = 3 - b where a = 1", "19/2067: UNIQUE constraint failed: u.a, u.b"},
		{"update u set b = b + 10", ""},
		{"update u set k = 9, x = 10 where k = 1", ""},
		{"update u set k = 9, x = 10 where k = 2", "19/2067: UNIQUE constraint failed: u.x"},
		{"update u set k = 1, x = 10 where k = 2", "19/2067: UNIQUE constraint failed: u.x"},
		{"update u set k = 1, x = 11 where k = 2", "19/1555: UNIQUE constraint failed: u.k"},
		{"update u set k = k + 5, x = x - 10", ""},
		{"update u set e = 'p' where x = 20", "19/2067: UNIQUE constraint failed: u.e"},
		{"update u set v = 9 where e = 'q'", ""},
		{"update u set e = 'z' where e = 'q'", ""},
		{"update u set b = null, e = 'p' where k = 2", "19/1299: NOT NULL constraint failed: u.b"},
		{"update m set c = 10 where a = 1 and b = 1", ""},
		{"update m set c = 10 where a = 2", "19/2067: UNIQUE constraint failed: m.c"},
		{"update m set b = b + 1, c = c + 1 where b = 1", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"update m set b = 3 - b, c = c + 1 where a = 9", ""},
		{"delete from u where x = 10", ""},
		{"delete from u where a = 1 and b >= 1", ""},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) { uniqueStep(t, c.src, c.want) })
	}

	t.Run("should change the rows in its own order, which is that of the access, and give the error and the advice that hold for it", func(t *testing.T) {
		const advice = "; the UPDATE changes the row that has these values after this one; write two in one transaction: where no value is negative before or after, SET n = -1 - (n + 1) in place of SET n = n + 1, and then SET n = -1 - n WHERE n < 0; otherwise give each row values that no row has, and then each row its new values, by its key"
		d := newDuo(t, 0, "create table t (k int primary key, n int, v int) strict, without rowid", "create unique index tn on t (n)", "create index tv on t (v desc)",
			"insert into t values (1, 1, 1), (2, 2, 2), (3, 3, 3)")
		got := d.i.exec("update t set n = n + 1")
		is.Equal(t, "19/2067: UNIQUE constraint failed: t.n", got.err)
		is.Equal(t, "UNIQUE constraint failed: t.n"+advice, got.message)
		d.same()
		// In the order of the key the first row takes the value of the second. By tv, the last comes first.
		is.Equal(t, "", d.i.exec("update t set n = n + 1 where v > 0").err)
		is.Equal(t, "", d.i.exec("update t set n = n - 1").err)
		d.same()
		is.Equal(t, "UNIQUE constraint failed: t.n"+advice, d.i.exec("update t set n = n - 1 where v > 0").message)
		is.Equal(t, "UNIQUE constraint failed: t.k"+advice, d.i.exec("update t set k = k + 1").message)
		// The row that has the values is one that the update has changed, or does not change.
		is.Equal(t, "UNIQUE constraint failed: t.n", d.i.exec("update t set n = 5").message)
		is.Equal(t, "UNIQUE constraint failed: t.n", d.i.exec("update t set n = n + 1 where k = 1").message)
		is.Equal(t, "UNIQUE constraint failed: t.n", d.i.exec("insert into t values (4, 1, 1)").message)
		d.same()
	})

	t.Run("should give no advice where no order of the rows helps, since rows get the same values", func(t *testing.T) {
		const texts = "update t set s = s || 'b' where k < 3"
		d := newDuo(t, 0, "create table t (k int primary key, n int unique, s text unique, x int) strict, without rowid", "insert into t values (1, 1, 'a', 7), (2, 5, 'ab', 7), (3, 6, 'c', 7)")
		for _, src := range []string{"update t set n = 5", "update t set s = 'ab'", "update t set n = 6 where k < 4", "update t set k = 3 where k <> 2", "update t set n = 6, s = s || 'x'",
			"update t set n = n - n + 5", "update t set n = 5, s = lower(hex(randomblob(4)))"} {
			got := d.i.exec(src)
			is.True(t, strings.HasPrefix(got.message, "UNIQUE constraint failed: "), src)
			is.True(t, !strings.Contains(got.message, ";"), src+": "+got.message)
		}
		// The row in the way moves to NULL, which no other row has.
		is.True(t, strings.HasPrefix(d.i.exec("update t set n = case k when 1 then 5 end").message, "UNIQUE constraint failed: t.n; the UPDATE changes "))
		// Where the values are no integers, the advice does without arithmetic.
		is.Equal(t, "UNIQUE constraint failed: t.s; the UPDATE changes the row that has these values after this one; "+
			"write one in a transaction that gives each row values that no row has, and then one for each row, by its key, with its new values", d.i.exec(texts).message)
		d.same()
		want := newDuo(t, 0, "create table t (k int primary key, n int unique, s text, x int) strict, without rowid", "insert into t values (1, 1, 'a', 7), (2, 5, 'ab', 7), (3, 6, 'c', 7)")
		want.run(texts).ok()
		d.begin()
		d.run("update t set s = 'x' || hex(s) where k < 3").ok()
		d.run("update t set s = 'ab' where k = 1").ok()
		d.run("update t set s = 'abb' where k = 2").ok()
		d.end(true)
		is.EqualSlice(t, want.o.run(t, "select * from t order by k").rows, d.i.query("select * from t order by k").rows)
	})

	t.Run("should give each row a value that no row has and then its new one, by its key, as the advice says where a value is negative", func(t *testing.T) {
		const rows, src = "insert into t values (1, -3), (2, -2), (3, 4)", "update t set n = n + 1 where k < 3"
		d, want := newDuo(t, 0, "create table t (k int primary key, n int unique) strict, without rowid", rows), newDuo(t, 0, "create table t (k int primary key, n int) strict, without rowid", rows)
		want.run(src).ok()
		is.True(t, strings.HasSuffix(d.i.exec(src).message, "otherwise give each row values that no row has, and then each row its new values, by its key"))
		d.begin()
		for _, src := range []string{"update t set n = 100 + k where k < 3", "update t set n = -2 where k = 1", "update t set n = -1 where k = 2"} {
			d.run(src).ok()
		}
		d.end(true)
		is.EqualSlice(t, want.o.run(t, "select * from t order by k").rows, d.i.query("select * from t order by k").rows)
	})

	t.Run("should run the two updates that the advice names, in one transaction, for the rows that the one gives without the constraint", func(t *testing.T) {
		const rows = "insert into t values (1, 1), (2, 2), (3, 3), (4, null)"
		for _, where := range []string{"", " where n >= 2"} {
			d, want := newDuo(t, 0, "create table t (k int primary key, n int unique) strict, without rowid", rows), newDuo(t, 0, "create table t (k int primary key, n int) strict, without rowid", rows)
			src := "update t set n = n + 1" + where
			want.run(src).ok()
			is.True(t, strings.Contains(d.i.exec(src).message, "SET n = -1 - (n + 1) in place of SET n = n + 1, and then SET n = -1 - n WHERE n < 0"))
			d.begin()
			d.run("update t set n = -1 - (n + 1)" + where).ok()
			d.run("update t set n = -1 - n where n < 0").ok()
			d.end(true)
			is.EqualSlice(t, want.o.run(t, "select * from t order by k").rows, d.i.query("select * from t order by k").rows)
			d.i.restart(true, engine.Options{})
			d.same()
		}
	})
}

func TestEngine_updateUniqueForeignKey(t *testing.T) {
	const (
		tail  = ") strict, without rowid"
		start = "UNIQUE constraint failed: p.n; the UPDATE changes the row that has these values after this one, and a foreign key holds for them at the end of each statement; "
		write = "write INSERT with every column of each row and its new values, ON CONFLICT (k) DO UPDATE SET n = excluded.n, and put a row that gives values up before the one that takes them; where rows exchange values, put each of them first once more, with values that no row has"
		key   = "no rewrite as one statement is known, as the table has no other primary key or unique NOT NULL column by which an INSERT with ON CONFLICT finds the row"
	)
	for _, c := range []struct {
		name         string
		setup        []string
		src, message string
		rewrite      string
	}{
		{"a unique column that a key references", []string{"create table p (k int primary key, n int unique, v int" + tail, "create table c (k int primary key, n int references p (n)" + tail, "insert into p values (1, 1, 5), (2, 2, 6)", "insert into c values (1, 2)"},
			"update p set n = n + 1", start + write, "insert into p values (2, 3, 6), (1, 2, 5) on conflict (k) do update set n = excluded.n"},
		{"a unique column with a key of its own", []string{"create table q (n int primary key" + tail, "create table p (k int primary key, n int unique references q (n), v int" + tail, "insert into q values (1), (2), (3)", "insert into p values (1, 1, 5), (2, 2, 6)"},
			"update p set n = n + 1", start + write, "insert into p values (2, 3, 6), (1, 2, 5) on conflict (k) do update set n = excluded.n"},
		{"the primary key that a key references", []string{"create table p (n int primary key, v int" + tail, "create table c (k int primary key, n int references p (n)" + tail, "insert into p values (1, 5), (2, 6)", "insert into c values (1, 2)"},
			"update p set n = n + 1", start + key, ""},
		{"the primary key that a key references beside a unique column", []string{"create table p (n int primary key, v int not null unique" + tail, "create table c (k int primary key, n int references p (n)" + tail, "insert into p values (1, 5), (2, 6)", "insert into c values (1, 2)"},
			"update p set n = n + 1", start + strings.ReplaceAll(write, "(k)", "(v)"), "insert into p values (3, 6), (2, 5) on conflict (v) do update set n = excluded.n"},
		{"the primary key that a key references beside a unique column that can be NULL", []string{"create table p (n int primary key, v int unique" + tail, "create table c (k int primary key, n int references p (n)" + tail, "insert into p values (1, 5), (2, 6)", "insert into c values (1, 2)"},
			"update p set n = n + 1", start + key, ""},
	} {
		t.Run("should give advice that keeps the foreign key of "+c.name, func(t *testing.T) {
			d := newDuo(t, 0, c.setup...)
			before := d.i.state()
			is.Equal(t, c.message, d.i.exec(c.src).message)
			is.Equal(t, before, d.i.state())
			// What the advice without a foreign key would say breaks the key, in both.
			d.run(strings.Replace(c.src, "n + 1", "-1 - (n + 1)", 1)).is("19/787: FOREIGN KEY constraint failed")
			if c.rewrite == "" {
				return
			}
			d.run(c.rewrite).ok()
			d.same()
			is.EqualSlice(t, []string{"2,5", "3,6"}, d.i.query("select n, v from p order by v").rows)
		})
	}

	t.Run("should give that advice where another unique column that the update sets has the foreign key, and advice for rows that exchange values that runs", func(t *testing.T) {
		d := newDuo(t, 0, "create table p (k int primary key, v int unique, n int unique"+tail, "create table c (k int primary key, v int references p (v)"+tail, "insert into p values (1, 1, 1), (2, 2, 2)", "insert into c values (1, 2)")
		got := d.i.exec("update p set n = n + 1, v = v + 1").message
		is.True(t, strings.Contains(got, "write INSERT with every column of each row and its new values, ON CONFLICT (k) DO UPDATE SET n = excluded.n, v = excluded.v, and put a row"), got)
		d.run("update p set n = -1 - (n + 1), v = -1 - (v + 1)").is("19/787: FOREIGN KEY constraint failed")
		d.run("insert into p values (2, 3, 3), (1, 2, 2) on conflict (k) do update set n = excluded.n, v = excluded.v").ok()
		d.run("insert into p values (1, 99, 99), (2, 2, 2), (1, 3, 3) on conflict (k) do update set n = excluded.n, v = excluded.v").ok()
		is.EqualSlice(t, []string{"1,3,3", "2,2,2"}, d.i.query("select * from p order by k").rows)
		// Three rows that exchange the values of the two columns the other way round.
		d.run("insert into p values (3, 1, 1), (1, 97, 97), (2, 98, 98), (3, 99, 99), (1, 2, 1), (2, 1, 3), (3, 3, 2) on conflict (k) do update set n = excluded.n, v = excluded.v").ok()
		is.EqualSlice(t, []string{"1,2,1", "2,1,3", "3,3,2"}, d.i.query("select * from p order by k").rows)
		d.same()
	})

	t.Run("should give the other advice where the foreign key has other columns", func(t *testing.T) {
		d := newDuo(t, 0, "create table p (k int primary key, n int unique, v int unique"+tail, "create table c (k int primary key, v int references p (v)"+tail, "insert into p values (1, 1, 5), (2, 2, 6)", "insert into c values (1, 6)")
		got := d.i.exec("update p set n = n + 1").message
		is.True(t, strings.HasPrefix(got, "UNIQUE constraint failed: p.n; the UPDATE changes the row that has these values after this one; write two in one transaction: "), got)
		d.run("update p set n = -1 - (n + 1)").ok()
		d.run("update p set n = -1 - n where n < 0").ok()
		is.EqualSlice(t, []string{"1,2,5", "2,3,6"}, d.i.query("select * from p order by k").rows)
		d.same()
	})
}

func TestEngine_upsertUnique(t *testing.T) {
	const update = " do update set v = v + excluded.v"
	for _, c := range []struct{ src, want string }{
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (e)" + update, ""},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (E) do nothing", ""},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (k)" + update, "19/2067: UNIQUE constraint failed: u.e"},
		{"insert into u values ('p', 2, 9, 9, 9, 100) on conflict (k)" + update, ""},
		{"insert into u values ('p', 2, 9, 9, 9, 100) on conflict (e)" + update, ""},
		{"insert into u values ('p', 2, 9, 9, 9, 100) on conflict (x)" + update, "19/1555: UNIQUE constraint failed: u.k"},
		{"insert into u values ('p', 9, 9, 9, 20, 100) on conflict (x)" + update, ""},
		{"insert into u values ('n', 9, 1, 2, 9, 100) on conflict (b, a)" + update, ""},
		{"insert into u values ('n', 9, null, 1, 9, 100) on conflict (a, b)" + update, ""},
		{"insert into u values (null, 9, 9, 9, 9, 100) on conflict (e)" + update, ""},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (a)" + update, "1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (a, b, k)" + update, "1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict do nothing", ""},
		{"insert into u values ('n', 1, 9, 9, 9, 100) on conflict do nothing", ""},
		{"insert into u values ('n', 9, 1, 1, 9, 100), ('o', 9, 8, 8, 8, 8), ('o', 10, 7, 7, 7, 7) on conflict do nothing", ""},
		{"insert into u values ('n', 9, 1, null, 9, 100) on conflict do nothing", "19/1299: NOT NULL constraint failed: u.b"},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (e) do update set k = excluded.k, x = excluded.x", ""},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (e) do update set k = 2", "19/1555: UNIQUE constraint failed: u.k"},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (e) do update set x = 20", "19/2067: UNIQUE constraint failed: u.x"},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (e) do update set k = null", "19/1299: NOT NULL constraint failed: u.k"},
		{"insert into u values ('p', 9, 9, 9, 9, 100) on conflict (e) do update set k = excluded.k where v > 5", ""},
		{"insert into u values ('p', 8, 9, 9, 9, 1), ('p', 9, 9, 9, 9, 1), ('y', 8, 7, 7, 7, 7) on conflict (e) do update set k = excluded.k, v = v + 1", ""},
		{"insert into m values (7, 7, 10), (7, 7, 20) on conflict (c) do update set a = excluded.a, b = excluded.b", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into m values (7, 7, 10), (7, 8, 20) on conflict (c) do update set a = excluded.a, b = excluded.b", ""},
		{"insert into m values (1, 1, 77) on conflict (a, b) do update set c = excluded.c", ""},
		{"insert into m values (1, 1, 20) on conflict (a, b) do update set c = excluded.c", "19/2067: UNIQUE constraint failed: m.c"},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) { uniqueStep(t, c.src, c.want) })
	}

	t.Run("should refuse to set a column of the target", func(t *testing.T) {
		d := newDuo(t, 0, uniqueTables...)
		is.True(t, strings.Contains(d.run("insert into u values ('p', 9, 9, 9, 9, 100) on conflict (a, b) do update set b = 2").got.message, "assignment to a column of the conflict target"))
		d.same()
	})
}

func TestEngine_queryUnique(t *testing.T) {
	d := newDuo(t, 0, uniqueTables...)
	for _, src := range []string{
		"select * from u where e = 'p'",
		"select k, x from u where x = 10",
		"select k from u where x is null",
		"select k from u where a = 1 and b = 2",
		"select k from u where a = 1",
		"select k from u where a is null and b = 1",
		"select k from u where x > 5",
		"select x from u",
		"select distinct b from u",
		"select count(*), max(x) from u where a = 1",
		"select u.k, m.c from m join u on u.x = m.c",
		"select u.k, m.c from u left join m on m.c = u.x",
	} {
		t.Run("should give SQLite's rows by every path for "+src, func(t *testing.T) { d.draws(false, src) })
	}
	for _, src := range []string{
		"select k, x from u order by x, k",
		"select k, x from u order by x desc, k desc",
		"select k, x from u order by x, k desc",
		"select k, x, v from u order by x, v desc, k",
		"select k, a, b from u order by a, b, k desc limit 3",
		"select k, x from u where x is null order by v desc, k",
		"select x, k from u order by x desc, k limit 4",
	} {
		t.Run("should give SQLite's rows in its order by every path for "+src, func(t *testing.T) { d.draws(true, src) })
	}

	t.Run("should read by the unique index as by any other", func(t *testing.T) {
		got := d.i.queryValues("select k from u where e = 'q'", nil)
		is.Equal(t, "sqlite_autoindex_u_1", got.access.Index)
		got = d.i.queryValues("select k from u where x = 10", nil)
		is.Equal(t, "ux", got.access.Index)
	})
}

// TestEngine_uniqueAdvice follows the advice of each refusal that has to do with uniqueness, and requires that s4ql
// then has the rows that SQLite has after the refused form.
func TestEngine_uniqueAdvice(t *testing.T) {
	const tail = ") strict, without rowid"
	const t2 = "create table t (k int primary key, a int, b int" + tail
	const rows = "insert into t values (1, 1, 1), (2, 2, 2), (3, null, 3)"
	const target = "DO UPDATE without a conflict target; name the columns of one key or constraint of uniqueness, as in ON CONFLICT (email) DO UPDATE"
	const second = "second ON CONFLICT clause; write one ON CONFLICT DO NOTHING if every clause does nothing and together they name the key and every other unique set of the table, and otherwise, for one row at a time and in one transaction, look for the row with the values of each clause, in their order, where one without a target stands for the key and every other unique set, the last declared first, but a key of one INTEGER column before the others of its table, and at the first that there is, run its change as an UPDATE, or nothing for DO NOTHING, and if there is none, the INSERT without a clause"
	const replace = "INSERT OR REPLACE; write ON CONFLICT (key) DO UPDATE SET, and set every column other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete every row with another key that has unique values of it, and delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL, " +
		"since REPLACE deletes the row and inserts a new one, which also has the default of a NOT NULL column in place of NULL"
	const duplicate = "insert into t values (4, 1, 4)"
	const failed = "19/2067: UNIQUE constraint failed: t.a"
	for _, c := range []struct {
		// message refuses the last of the statements refused, which SQLite runs, and then those of rest, where s4ql runs
		// those of instead. The error of the last is fails on both sides.
		message                string
		refused, rest, instead []string
		fails                  string
		// query reads the rows of SQLite, and ours those of s4ql if it is not empty.
		query, ours string
	}{
		{"UNIQUE on the columns of the PRIMARY KEY; leave it out, since the key is unique", []string{"create table t (k int primary key, a int, b int, unique (k)" + tail},
			[]string{rows, "insert into t values (1, 9, 9)"}, []string{t2, rows, "insert into t values (1, 9, 9)"}, "19/1555: UNIQUE constraint failed: t.k", "select * from t order by k", ""},
		{"PRIMARY KEY on the columns of a UNIQUE; leave the UNIQUE out, since the key is unique", []string{"create table t (k int unique, a int, b int, primary key (k)" + tail},
			[]string{rows, "insert into t values (1, 9, 9)"}, []string{t2, rows, "insert into t values (1, 9, 9)"}, "19/1555: UNIQUE constraint failed: t.k", "select * from t order by k", ""},
		{"second UNIQUE on the same columns; leave it out, since it changes nothing", []string{"create table t (k int primary key, a int unique, b int, unique (a)" + tail},
			[]string{rows, duplicate}, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, duplicate}, failed, "select * from t order by k", ""},
		{"CONSTRAINT name of a UNIQUE; leave it out, since a name changes nothing", []string{"create table t (k int primary key, a int, b int, constraint one unique (a)" + tail},
			[]string{rows, duplicate}, []string{"create table t (k int primary key, a int, b int, unique (a)" + tail, rows, duplicate}, failed, "select * from t order by k", ""},
		{"ON CONFLICT ABORT in a UNIQUE; leave it out, since it changes nothing", []string{"create table t (k int primary key, a int unique on conflict abort, b int" + tail},
			[]string{rows, duplicate}, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, duplicate}, failed, "select * from t order by k", ""},
		{"ON CONFLICT IGNORE in a UNIQUE; leave it out, and write ON CONFLICT DO NOTHING in the INSERT, with the columns of the UNIQUE as its target", []string{"create table t (k int primary key, a int unique on conflict ignore, b int" + tail},
			[]string{rows, "insert into t values (4, 1, 4), (5, 5, 5)"}, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (4, 1, 4), (5, 5, 5) on conflict (a) do nothing"}, "", "select * from t order by k", ""},
		{"ON CONFLICT REPLACE in a UNIQUE; leave it out, and before the INSERT, for one row at a time and in the same transaction, delete the row with another key that has the values, unless it has other unique values of the new row too", []string{"create table t (k int primary key, a int unique on conflict replace, b int" + tail},
			[]string{rows, duplicate}, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "delete from t where a = 1", duplicate}, "", "select * from t order by k", ""},
		{"ON CONFLICT REPLACE in a UNIQUE; leave it out, and before the INSERT, for one row at a time and in the same transaction, delete the row with another key that has the values, unless it has other unique values of the new row too", []string{"create table t (k int primary key, a int unique on conflict replace, b int unique" + tail},
			[]string{rows, "insert into t values (4, 1, 1)"}, []string{"create table t (k int primary key, a int unique, b int unique" + tail, rows, "insert into t values (4, 1, 1)"}, "19/2067: UNIQUE constraint failed: t.b", "select * from t order by k", ""},
		{"ON CONFLICT FAIL in a UNIQUE; leave it out, and if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit if it is of the UNIQUE, which keeps the rows before it, and roll back for any other error",
			[]string{"create table t (k int primary key, a int unique on conflict fail, b int" + tail},
			[]string{rows, "insert into t values (5, 5, 5), (4, 1, 4), (6, 6, 6)"}, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (5, 5, 5)", duplicate}, failed, "select * from t order by k", ""},
		{"DESC in a UNIQUE; leave it out, since the same values are unique, and write CREATE UNIQUE INDEX for an index in that order", []string{"create table t (k int primary key, a int, b int, unique (a desc)" + tail},
			[]string{rows, duplicate}, []string{t2, "create unique index ta on t (a desc)", rows, duplicate}, failed, "select * from t order by a desc, k", ""},
		{"ASC in a UNIQUE; leave it out, since it changes nothing", []string{"create table t (k int primary key, a int, b int, unique (a asc)" + tail},
			[]string{rows, duplicate}, []string{"create table t (k int primary key, a int, b int, unique (a)" + tail, rows, duplicate}, failed, "select * from t order by k", ""},
		{"column named twice in a UNIQUE; name it once", []string{"create table t (k int primary key, a int, b int, unique (a, a)" + tail},
			[]string{rows, "insert into t values (4, 4, 4)"}, []string{"create table t (k int primary key, a int, b int, unique (a)" + tail, rows, "insert into t values (4, 4, 4)"}, "", "select * from t order by k", ""},
		{"COLLATE NOCASE in a UNIQUE; leave it out, and write lower(?) for every value of the column, with the text as written in another column if you need it", []string{"create table t (k int primary key, a text, unique (a collate nocase)" + tail},
			[]string{"insert into t values (1, 'Ab')", "insert into t values (2, 'aB') on conflict do nothing"},
			[]string{"create table t (k int primary key, a text, name text, unique (a)" + tail, "insert into t values (1, lower('Ab'), 'Ab')", "insert into t values (2, lower('aB'), 'aB') on conflict do nothing"}, "", "select k, a from t order by k", "select k, name from t order by k"},
		{"partial UNIQUE INDEX; add a column that has the value where the WHERE holds and NULL elsewhere, and make the unique index on it, since NULLs are never equal", []string{t2, "create unique index ta on t (a) where b > 0"},
			[]string{"insert into t values (1, 1, 0), (2, 1, 0), (3, 1, 1)", "insert into t values (4, 1, 2), (5, 1, 0) on conflict do nothing"},
			[]string{"create table t (k int primary key, a int, b int, live int" + tail, "create unique index ta on t (live)", "insert into t values (1, 1, 0, null), (2, 1, 0, null), (3, 1, 1, 1)", "insert into t values (4, 1, 2, 1), (5, 1, 0, null) on conflict do nothing"},
			"", "select k, a, b from t order by k", ""},
		{"UNIQUE INDEX on an expression; store the value of the expression in a column of its own, and make the unique index on that", []string{t2, "create unique index ta on t (a + b)"},
			[]string{"insert into t values (1, 1, 2)", "insert into t values (2, 2, 1), (3, 2, 2) on conflict do nothing"},
			[]string{"create table t (k int primary key, a int, b int, total int" + tail, "create unique index ta on t (total)", "insert into t values (1, 1, 2, 1 + 2)", "insert into t values (2, 2, 1, 2 + 1), (3, 2, 2, 2 + 2) on conflict do nothing"},
			"", "select k, a, b from t order by k", ""},
		{"COLLATE in a UNIQUE INDEX; leave it out, and for one that ignores case store lower(?) in a column of its own, and make the unique index on that",
			[]string{"create table t (k int primary key, a text" + tail, "create unique index ta on t (a collate nocase)"},
			[]string{"insert into t values (1, 'Ab')", "insert into t values (2, 'aB'), (3, 'c') on conflict do nothing"},
			[]string{"create table t (k int primary key, a text, l text" + tail, "create unique index ta on t (l)", "insert into t values (1, 'Ab', lower('Ab'))", "insert into t values (2, 'aB', lower('aB')), (3, 'c', lower('c')) on conflict do nothing"},
			"", "select k, a from t order by k", ""},
		{target, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (4, 1, 4), (5, 5, 5) on conflict do update set b = excluded.b"}, nil,
			[]string{"insert into t values (4, 1, 4), (5, 5, 5) on conflict (a) do update set b = excluded.b"}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (4, 1, 4), (2, 5, 5), (6, 6, 6) on conflict (k) do nothing on conflict (a) do nothing"}, nil,
			[]string{"insert into t values (4, 1, 4), (2, 5, 5), (6, 6, 6) on conflict do nothing"}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (4, 1, 4) on conflict (k) do update set b = 7 on conflict (a) do update set b = excluded.b"}, nil,
			[]string{"update t set b = 4 where a = 1"}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (1, 2, 9) on conflict (k) do update set b = 7 on conflict (a) do update set b = 8"}, nil,
			[]string{"update t set b = 7 where k = 1"}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (4, 1, 4) on conflict (k) do update set b = 7 on conflict do nothing"}, nil,
			[]string{}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert into t values (4, 1, 4) on conflict (k) do nothing on conflict do update set b = excluded.b"}, nil,
			[]string{"update t set b = 4 where a = 1"}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k int primary key, a int unique, b int unique, c int" + tail, "insert into t values (1, 10, 20, 0), (2, 30, 40, 0)", "insert into t values (3, 10, 40, 1) on conflict (k) do nothing on conflict do update set c = 1"}, nil,
			[]string{"update t set c = 1 where b = 40"}, "", "select * from t order by k", ""},
		{second, []string{"create table t (k integer primary key, a int unique, b int unique, c int" + tail, "insert into t values (1, 10, 20, 0), (2, 30, 40, 0)", "insert into t values (1, 30, 99, 1) on conflict (b) do nothing on conflict do update set c = 1"}, nil,
			[]string{"update t set c = 1 where k = 1"}, "", "select * from t order by k", ""},
		{replace, []string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert or replace into t values (2, 1, 9)"}, nil,
			[]string{"delete from t where a = 1", "insert into t values (2, 1, 9) on conflict (k) do update set a = excluded.a, b = excluded.b"}, "", "select * from t order by k", ""},
		{"INSERT OR IGNORE; write ON CONFLICT DO NOTHING, which skips a row for its key and its other unique values, while OR IGNORE also skips a row that has NULL in a NOT NULL column",
			[]string{"create table t (k int primary key, a int unique, b int" + tail, rows, "insert or ignore into t values (4, 1, 4), (5, 5, 5)"}, nil,
			[]string{"insert into t values (4, 1, 4), (5, 5, 5) on conflict do nothing"}, "", "select * from t order by k", ""},
	} {
		last := c.refused[len(c.refused)-1]
		t.Run("should follow the advice for "+last, func(t *testing.T) {
			i, o := newInstance(t, engine.Options{}), newOracle(t)
			fresh := len(c.rest) > 0
			for _, src := range c.refused[:len(c.refused)-1] {
				is.Equal(t, "", o.run(t, src).err, src)
				is.Equal(t, "", i.exec(src).err, src)
			}
			message, _, _ := strings.Cut(i.exec(last).message, " (at offset ")
			is.Equal(t, "s4ql: not supported: "+c.message, message)
			if fresh && len(c.refused) > 1 {
				// The advice changes the table too.
				is.Equal(t, "", i.exec("drop table t").err)
			}
			run := func(srcs []string, exec func(src string) string) {
				for n, src := range srcs {
					want := ""
					if n == len(srcs)-1 {
						want = c.fails
					}
					is.Equal(t, want, exec(src), src)
				}
			}
			run(append([]string{last}, c.rest...), func(src string) string { return o.run(t, src).err })
			run(c.instead, func(src string) string { return i.exec(src).err })
			want, got := o.run(t, c.query), i.query(cmp.Or(c.ours, c.query))
			is.Equal(t, "", want.err+got.err)
			is.EqualSlice(t, want.rows, got.rows)
			is.True(t, len(want.rows) > 0)
		})
	}

	t.Run("should roll the transaction back when an insert fails, as ON CONFLICT ROLLBACK does", func(t *testing.T) {
		i, o := newInstance(t, engine.Options{}), newOracle(t)
		const setup, first = "create table t (k int primary key, a int unique%v" + tail, "insert into t values (1, 1)"
		message, _, _ := strings.Cut(i.exec(fmt.Sprintf(setup, " on conflict rollback")).message, " (at offset ")
		is.Equal(t, "s4ql: not supported: ON CONFLICT ROLLBACK in a UNIQUE; leave it out, and roll the transaction back when an INSERT or UPDATE fails for the constraint", message)
		for _, src := range []string{fmt.Sprintf(setup, " on conflict rollback"), first, "begin", "insert into t values (2, 2)"} {
			is.Equal(t, "", o.run(t, src).err, src)
		}
		is.Equal(t, failed, o.run(t, "insert into t values (3, 1)").err)
		is.Equal(t, "", i.exec(fmt.Sprintf(setup, "")).err)
		is.Equal(t, "", i.exec(first).err)
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", i.exec("insert into t values (2, 2)").err)
		is.Equal(t, failed, i.exec("insert into t values (3, 1)").err)
		is.NotError(t, i.c.Rollback(t.Context()))
		is.EqualSlice(t, o.run(t, "select * from t").rows, i.query("select * from t").rows)
	})
}

func TestEngine_uniqueEvents(t *testing.T) {
	t.Run("should say whether a create index is of a unique index, which columns an upsert takes for a conflict, and which code a broken constraint has", func(t *testing.T) {
		h := &events{}
		options := forward()
		options.Logger = slog.New(h)
		i := newInstance(t, options)
		is.Equal(t, "", i.exec("create table t (k int primary key, a int, b int, unique (a, b)) strict, without rowid").err)
		none := "<none>"
		for _, c := range []struct{ src, unique, target, code string }{
			{"create unique index tb on t (b)", "true", none, none},
			{"create unique index tb on t (b)", "true", none, "1"},
			{"create index ta on t (a)", "false", none, none},
			{"drop index ta", none, none, none},
			{"insert into t values (1, 1, 1)", none, none, none},
			{"insert into t values (2, 1, 1)", none, none, "2067"},
			{"insert into t values (1, 2, 2)", none, none, "1555"},
			{"insert into t values (2, 1, 1) on conflict (B, a) do nothing", none, "B,a", none},
			{"insert into t values (2, 1, 1) on conflict (k) do update set a = 1", none, "k", "2067"},
			{"insert into t values (2, 1, 1) on conflict do nothing", none, "", none},
		} {
			_, _ = i.c.Exec(t.Context(), c.src)
			e, _ := h.last(t)
			got := []string{}
			for _, name := range []string{"statement.index.unique", "statement.insert.conflict", "sqlite.extended_code"} {
				v, ok := e[name]
				if !ok {
					v = none
				}
				got = append(got, v)
			}
			is.EqualSlice(t, []string{c.unique, c.target, c.code}, got, c.src)
		}
	})
}

func TestEngine_uniqueBeside(t *testing.T) {
	t.Run("should enforce an index that comes after a statement was prepared, and let go of it once it is dropped", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, n int) strict, without rowid", "insert into t values (1, 1)")
		const insert, upsert = "insert into t values (?, 1)", "insert into t values (?, 1) on conflict (n) do nothing"
		d.run(insert, int64(2)).ok()
		d.run(upsert, int64(3)).is("1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint")
		d.run("delete from t where k = 2").ok()
		d.run("create unique index tn on t (n)").ok()
		d.run(insert, int64(2)).is("19/2067: UNIQUE constraint failed: t.n")
		d.run(upsert, int64(3)).ok()
		d.run("drop index tn").ok()
		d.run(insert, int64(2)).ok()
		d.same()
	})

	t.Run("should take a failed statement alone back in a transaction, and all with a roll back", func(t *testing.T) {
		d := newDuo(t, 0, uniqueTables...)
		before := d.same()
		for _, commit := range []bool{false, true} {
			d.begin()
			d.run("delete from u where k = 1").ok()
			d.run("insert into u values ('p', 11, 1, 1, 10, 1)").ok()
			d.run("insert into u values ('s', 12, 5, 5, 5, 5), ('s', 13, 6, 6, 6, 6)").is("19/2067: UNIQUE constraint failed: u.e")
			d.run("create unique index uv on u (v)").ok()
			d.run("update u set v = 2").is("19/2067: UNIQUE constraint failed: u.v")
			d.run("update u set x = 99 where x = 10").ok()
			d.run("update u set x = 10 where x = 20").ok()
			d.run("update u set x = 20 where x = 99").ok()
			d.end(commit)
			after := d.same()
			is.Equal(t, commit, after != before)
			for _, empty := range []bool{false, true} {
				d.i.restart(empty, engine.Options{})
				is.Equal(t, after, d.i.state())
			}
		}
	})
}

// begin a write transaction on both.
func (d *duo) begin() {
	d.t.Helper()
	is.NotError(d.t, d.i.c.Begin(d.t.Context()))
	is.Equal(d.t, "", d.o.run(d.t, "begin").err)
}

// end the transaction on both, with a commit if commit and with a roll back otherwise.
func (d *duo) end(commit bool) {
	d.t.Helper()
	src, end := "rollback", d.i.c.Rollback
	if commit {
		src, end = "commit", d.i.c.Commit
	}
	is.NotError(d.t, end(d.t.Context()), fmt.Sprint(src))
	is.Equal(d.t, "", d.o.run(d.t, src).err)
}

// uniqueSets of the table of the name and the columns, in SQLite's database: its primary key, and then those
// of its constraints and unique indexes in the order in which they were created.
func (o *oracle) uniqueSets(t testing.TB, table string, columns []stmttest.TableColumn) []stmttest.UniqueSet {
	t.Helper()
	sets := []stmttest.UniqueSet{{Columns: stmttest.KeyOf(columns)}}
	indexes, _ := o.tableIndexes(t, table, columns)
	for _, ix := range indexes {
		if !ix.GetUnique() {
			continue
		}
		set := stmttest.UniqueSet{Index: ix.GetIndex()}
		for _, c := range ix.GetColumns() {
			set.Columns = append(set.Columns, int(c.GetColumn()))
		}
		sets = append(sets, set)
	}
	return sets
}

// runUpdate runs the update u of the text src, with the arguments args as SQLite binds them, on SQLite. For an
// update that sets a column of a unique set, the order in which the rows change can decide whether it fails, and
// SQLite's planner may choose another order than s4ql writes, which is that of the access of the rules. So
// runUpdate also changes the rows one at a time in s4ql's order, as [pair.engineOrder] gives it, each by an
// update of that row alone. Where the first that fails there gives another error than SQLite's update, or only
// one of the two fails, SQLite's must be that of the first row that fails in SQLite's own order, as
// [pair.sqliteOrder] gives it. The answer is then that of s4ql's order, which SQLite's database is left with,
// and byRule is true. Otherwise the answer is that of SQLite's update as it stands.
func (p *pair) runUpdate(u *stmt.Update, src string, args []any) (want answer, byRule bool, failure string) {
	t, o := p.t, p.o
	t.Helper()
	table, columns := o.columns(t, u.Table.Value)
	if columns == nil || p.readOnly || !stmttest.SetsUnique(u, columns, o.uniqueSets(t, table, columns)) || o.prepare(t, src) != nil {
		return o.run(t, src, args...), false, ""
	}
	before, _ := o.changes(t)
	order, _, ok := p.engineOrder(u, args)
	first, sqlite := "", ""
	if ok {
		if first, _, ok = p.firstError(u, args, order); ok {
			if key := p.keyOrder(u.Table); p.y != nil && order != key {
				if byKey, _, _ := p.firstError(u, args, key); byKey != first {
					p.count("unique: update that the order of an index decides, which " + map[bool]string{true: "succeeds", false: "fails"}[first == ""])
				}
			}
			if by, _, planned := p.sqliteOrder(u, args); planned {
				sqlite, _, _ = p.firstError(u, args, by)
			}
		}
	}
	o.setChanges(t, before)
	is.Equal(t, "", o.run(t, "savepoint s4ql_unique").err)
	want = o.run(t, src, args...)
	if !ok || want.err == first {
		is.Equal(t, "", o.run(t, "release s4ql_unique").err)
		return want, false, ""
	}
	is.Equal(t, "", o.run(t, "rollback to s4ql_unique").err)
	is.Equal(t, "", o.run(t, "release s4ql_unique").err)
	if want.err != sqlite {
		return want, false, fmt.Sprintf("%q with %v: SQLite gives %v, and its rows one at a time in its order %q, and in that of s4ql %q", src, args, want, sqlite, first)
	}
	if first != "" {
		o.setChanges(t, 0)
		return answer{err: first}, true, ""
	}
	return p.changeInOrder(u, src, args, order), true, ""
}

// changeInOrder changes the rows of the update u, of the text src with the arguments args as SQLite binds them,
// one at a time in the order of the terms of an ORDER BY order, none of which fails, and gives the answer that
// the update would give in that order, with SQLite's count of changes as it would leave it.
func (p *pair) changeInOrder(u *stmt.Update, src string, args []any, order string) answer {
	t, o := p.t, p.o
	t.Helper()
	_, columns := o.columns(t, u.Table.Value)
	found, foundArgs, one, oneArgs := stmttest.RowQueries(u, stmttest.KeyNames(columns), order, args)
	if u.Returning.Present() {
		one += " " + src[u.Returning.Span.Start:u.Returning.Span.End]
	}
	is.Equal(t, "", o.run(t, found, foundArgs...).err)
	n, err := strconv.Atoi(o.run(t, "select count(*) from temp.s4ql_found").rows[0])
	is.NotError(t, err)
	var got answer
	for i := range n {
		a := o.run(t, one, append(slices.Clone(oneArgs), int64(i))...)
		is.Equal(t, "", a.err)
		got.columns, got.rows = a.columns, append(got.rows, a.rows...)
	}
	is.Equal(t, "", o.run(t, "drop table temp.s4ql_found").err)
	o.setChanges(t, int64(n))
	return got
}

// reachUnique counts what the write s, whose answer of the engine is got, did with the unique sets of its
// table, as [oracle.uniqueWrite] names it.
func (p *pair) reachUnique(s stmt.Statement, got answer) {
	p.t.Helper()
	if what := p.o.uniqueWrite(p.t, s, got, p.i.changes); what != "" {
		p.count("unique: " + what)
	}
	if strings.Contains(got.message, "; the UPDATE changes the row that has these values after this one; ") {
		_, ok := s.(*stmt.Update)
		is.True(p.t, ok, "the advice of an update for another statement: "+got.message)
		p.count("unique: update that fails for its own order of rows, with the advice")
	}
}

// uniqueWrite names what the write s, whose answer is got and which changed that number of rows if it
// succeeded, did with the unique sets of its table, as [stmttest.UniqueWrite] says, and its outcome. It is ""
// for another statement, and for a table without unique sets beside its key.
func (o *oracle) uniqueWrite(t testing.TB, s stmt.Statement, got answer, changes int64) string {
	t.Helper()
	outcome := ""
	switch {
	case strings.Contains(got.err, ": "):
		outcome = " that fails: " + uniqueKind(got.err)
	case got.err != "":
		outcome = " that fails: " + got.err
	}
	table, _ := tableWhere(s)
	switch s := s.(type) {
	case *stmt.CreateIndex:
		if s.Unique {
			return "create unique index" + outcome
		}
	case *stmt.DropIndex:
		return "drop index" + outcome
	case *stmt.Insert:
		table = s.Table
	}
	if table.Raw == "" {
		return ""
	}
	name, columns := o.columns(t, table.Value)
	if columns == nil {
		return ""
	}
	what := stmttest.UniqueWrite(s, columns, o.uniqueSets(t, name, columns))
	if what == "" {
		return ""
	}
	if outcome == "" {
		outcome = map[bool]string{true: " that changes no row", false: " that changes rows"}[changes == 0]
	}
	return what + outcome
}

// uniqueKind of an error's text: its message without the names, and which kind of set for a broken one.
func uniqueKind(err string) string {
	switch {
	case strings.HasPrefix(err, "19/2067: "):
		return "UNIQUE constraint failed of a unique set"
	case strings.HasPrefix(err, "19/1555: "):
		return "UNIQUE constraint failed of the key"
	case strings.Contains(err, "ON CONFLICT clause does not match"):
		return "ON CONFLICT clause does not match"
	case strings.Contains(err, "cannot be dropped"):
		return "index of a constraint cannot be dropped"
	case strings.Contains(err, "no such index"):
		return "no such index"
	}
	return messageKind(err)
}

func TestEngine_uniqueOrder(t *testing.T) {
	// tables are u, whose sets (email) and (a, b) have no NULL, and (n) and (b, c) have several rows with one;
	// v, with a unique index on code, and one on u and w, which takes NULL; and z, with a key of two columns that share
	// one with a unique set.
	tables := []string{
		"create table u (k int primary key, email text not null unique, n int unique, a int not null, b int not null, c int, unique (a, b), unique (b, c)) strict, without rowid",
		"create index u_c on u (c)",
		"insert into u values (1, 'e', null, 1, 1, null), (2, 'd', null, 1, 2, null), (3, 'c', 5, 2, 1, 3), (4, 'b', null, 2, 2, null), (5, 'a', 1, 1, 3, 3), (6, 'f', 2, 3, 1, 4)",
		"create table v (k int primary key, u int not null, code text not null, w int) strict, without rowid",
		"create unique index v_code on v (code)",
		"create unique index v_w on v (u, w desc)",
		"insert into v values (1, 1, 'z', null), (2, 1, 'y', null), (3, 2, 'x', 1), (4, 9, 'w', 1), (5, 5, 'v', null), (6, 5, 'u', 2)",
		"create table z (x int, y int, s int not null, t int, primary key (x, y)) strict, without rowid",
		"create unique index z_s on z (y, s)",
		"insert into z values (1, 1, 1, null), (1, 2, 1, null), (2, 1, 2, 7), (2, 2, 3, 7), (3, 1, 3, 1)",
		"create table z2 (x int, y int, s int not null, t int not null, primary key (x, y), unique (s, t)) strict, without rowid",
		"insert into z2 values (1, 1, 1, 3), (1, 2, 1, 2), (2, 1, 2, 7), (1, 3, 1, 1)",
	}

	t.Run("should take an order as total that holds every column of a unique set without NULL, and give SQLite's rows in SQLite's order", func(t *testing.T) {
		d := newDuo(t, 0, tables...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select * from u order by email limit 3"},
			{src: "select * from U order by EMAIL desc limit ?", args: []any{int64(4)}},
			{src: "select * from u order by a, b limit 3"},
			{src: "select n, k from u order by b desc, a limit 4"},
			// The columns of the set can come in any place.
			{src: "select k from u order by a, n desc, b limit 5"},
			{src: "select k from u order by n, email limit 4"},
			{src: "select k from u order by c desc, email desc limit 4"},
			{src: "select k from u where c is null order by email limit 2"},
			{src: "select k from u where email > 'a' and a > 1 order by email limit 2"},
			{src: "select email as c, n from u order by email limit 2"},
			{src: "select n, email from u order by 2 desc limit 2"},
			{src: "select n, email as x from u order by x limit 2"},
			{src: "select x.k from u as x order by x.email limit 5"},
			{src: "select k from u order by email limit 0"},
			// A set beside a key of several columns, one of which it shares.
			{src: "select * from z order by y desc, s limit 3"},
			{src: "select * from z order by s, y limit 3"},
			// Every table of a join, by its key or by a set.
			{src: "select u.k, v.k from u join v on v.u = u.k order by u.email, v.code limit 3"},
			{src: "select u.k, v.k from u join v on v.u = u.k order by v.code, u.k limit 3"},
			{src: "select u.k, v.k from u join v on v.u = u.k order by u.a, u.b, v.k desc limit 3"},
			{src: "select u.k, v.k from u join v on v.u = u.k order by v.code desc, u.b, u.a limit 3"},
			// A row without a match has NULL in the columns of v, and comes once for the row of u.
			{src: "select u.k, v.k from u left join v on v.u = u.k order by v.code, u.email limit 5"},
			{src: "select u.k, v.k from u left join v on v.u = u.k and v.w > 0 order by u.b, u.a, v.code limit 7"},
			{src: "select x.k, y.k from u as x join u as y on y.a = x.a order by x.email, y.a, y.b limit 6"},
			{src: "select u.k, v.k, z.t from u join v on v.u = u.k join z on z.x = u.b order by z.y, z.s, u.email, v.code limit 7"},
			// Subqueries.
			{src: "select k from v where u = (select k from u order by email desc limit 1)"},
			{src: "select k from v where u in (select k from u order by a, b limit 2) order by code limit 3"},
			{src: "select k from u where exists (select 1 from v order by code limit 1) order by email limit 3"},
			// Subqueries that run for each row.
			{src: "select k, (select v.k from v where v.u = u.k order by code desc limit 1) from u order by k"},
			{src: "select k from u where 3 in (select v.k from v where v.u < u.k order by code limit 3) order by email limit 4"},
			{src: "select k, (select x.n from u as x where x.c > u.c order by x.b, x.a limit 1) from u order by k"},
			// DISTINCT over the columns of a set that has no NULL, with others.
			{src: "select distinct email, n, c from u order by email limit 4"},
			{src: "select distinct a, c, b from u order by b, a desc limit 4"},
			{src: "select distinct u.email, u.n, v.w, v.code from u join v on v.u = u.k order by v.code, u.email limit 4"},
			// The rows of a common table expression and of a subquery in FROM.
			{src: "select n from (select n, email from u) order by email limit 3"},
			{src: "select n from (select n, email as e from u where a < 3) order by e desc limit 3"},
			{src: "with r as (select b, c, a from u) select c from r order by a, b limit 3"},
			{src: "with r (x, y) as (select n, email from u order by n, email limit 4) select x from r order by y limit 2"},
			{src: "select n from (select n, email from (select n, email, a from u order by a, b limit 5) where a < 3) order by email limit 3"},
			{src: "select n from (select n, email, count(*) over () as m from u) order by email limit 3"},
			{src: "select n from (select distinct n, email from u) order by email, n limit 3"},
			{src: "select n, code from (select u.n as n, v.code as code, u.email as e from u join v on v.u = u.k) order by code, e limit 4"},
			{src: "select n, code from (select u.n as n, v.code as code, u.email as e, count(*) over () as m from u left join v on v.u = u.k) order by code, e limit 4"},
			// The arms of a compound.
			{src: "select n from (select n, email from u order by email limit 3) union all select w from (select w, code from v order by code desc limit 2) order by 1 limit 4"},
			// The window of a row_number.
			{src: "select email, row_number() over (order by email desc) from u order by email limit 5"},
			{src: "select k, row_number() over (partition by c order by email) from u order by k"},
			{src: "select k, row_number() over (partition by a order by b desc) from u order by k"},
			// The columns of a PARTITION BY count, since the rows of a partition alone are ordered.
			{src: "select k, row_number() over (partition by email order by n) from u order by k"},
			{src: "select k, row_number() over (order by n, a, b) from u order by k"},
			{src: "select u.k, v.k, row_number() over (partition by u.a order by u.email, v.code) from u left join v on v.u = u.k order by u.k, v.k"},
			{src: "select email, row_number() over (order by email) from (select n, email, count(*) over () as m from u) order by email"},
			{src: "select n from (select n, email, row_number() over (partition by c order by email) as rn from u) where rn = 1 order by email limit 2"},
		} {
			d.draws(true, c.src, c.args...)
		}
	})

	t.Run("should refuse an order that can tie, with the set that would do and why another does not, and run what it says", func(t *testing.T) {
		d := newDuo(t, 0, tables...)
		const (
			tied    = "LIMIT under an ORDER BY that can tie; add the columns of a unique key of u to the ORDER BY, such as its primary key k; email, which is unique and NOT NULL, does in place of k"
			bodies  = "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; order by "
			number  = "row_number under an ORDER BY that can tie; add "
			join    = "LIMIT on a join without ORDER BY on both primary keys; include "
			null    = "; n is unique too, but several rows can have NULL there"
			tie     = "; n does not count, since NULL is allowed there"
			email   = "email, which is unique and NOT NULL, does in place of k"
			setOfZ  = "; y, which with s is unique and NOT NULL, does in place of "
			columns = "LIMIT under an ORDER BY that can tie; add the columns of a unique key of "
		)
		for _, c := range []struct {
			src, what, at string
			advice        []string
		}{
			{"select k from u order by n limit 3", tied + null, "3", []string{"select k from u order by n, k limit 3", "select k from u order by n, email limit 3", "select k from u order by email limit 3"}},
			{"select k from u order by b, c limit 3", tied + "; b, c are unique too, but several rows can have NULL there", "3", []string{"select k from u order by b, c, k limit 3", "select k from u order by b, c, email limit 3"}},
			{"select k from u order by a limit 3", tied, "3", []string{"select k from u order by a, k limit 3", "select k from u order by a, email limit 3"}},
			{"select k from u order by b limit 3", tied, "3", []string{"select k from u order by b, email limit 3"}},
			// The index u_c is not unique.
			{"select k from u order by c limit 3", tied, "3", []string{"select k from u order by c, email limit 3"}},
			{"select k from u where n = 5 order by n limit 3", tied + null, "3", []string{"select k from u where n = 5 order by n, k limit 3"}},
			{"select k from u limit 3", "LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of u, such as its primary key k; " + email, "3", []string{"select k from u order by k limit 3", "select k from u order by email limit 3"}},
			// The alias of an expression is no column, also one with the name of a column.
			{"select lower(email) as email from u order by email limit 3", strings.Replace(tied, "; email", "; u.email", 1), "3", []string{"select lower(email) as email from u order by email, u.email limit 3"}},
			{"select k from v order by u, w limit 3", columns + "v to the ORDER BY, such as its primary key k; code, which is unique and NOT NULL, does in place of k; u, w are unique too, but several rows can have NULL there", "3", []string{"select k from v order by u, w, code limit 3"}},
			{"select x from z order by x limit 3", "LIMIT under an ORDER BY that can tie; add y to the ORDER BY, so that it holds the primary key x, y of z", "3", []string{"select x from z order by x, y limit 3", "select x from z order by x, y, s limit 3"}},
			{"select x from z order by s limit 3", columns + "z to the ORDER BY, such as its primary key x, y" + setOfZ + "x, y", "3", []string{"select x from z order by s, y limit 3"}},
			// A set of one table says nothing of the rows of another.
			{"select v.k from u join v on v.u = u.k order by u.email limit 3", join + "v.k; v.code, which is unique and NOT NULL, does in place of v.k", "3", []string{"select v.k from u join v on v.u = u.k order by u.email, v.k limit 3", "select v.k from u join v on v.u = u.k order by u.email, v.code limit 3"}},
			{"select v.k from u left join v on v.u = u.k order by v.code limit 3", join + "u.k; u.email, which is unique and NOT NULL, does in place of u.k", "3", []string{"select v.k from u left join v on v.u = u.k order by v.code, u.email limit 3"}},
			{"select v.k from u join v on v.u = u.k order by v.code, u.n limit 3", join + "u.k; u.email, which is unique and NOT NULL, does in place of u.k; u.n is unique too, but several rows can have NULL there", "3", []string{"select v.k from u join v on v.u = u.k order by v.code, u.n, u.k limit 3"}},
			// Of a set that the order has a part of, the rest does.
			{"select x from z order by x, s limit 3", "LIMIT under an ORDER BY that can tie; add y to the ORDER BY, so that it holds the primary key x, y of z", "3", []string{"select x from z order by x, s, y limit 3"}},
			{"select t from z2 order by x, s limit 3", "LIMIT under an ORDER BY that can tie; add y to the ORDER BY, so that it holds the primary key x, y of z2; t, which with s is unique and NOT NULL, does in place of y", "3", []string{"select t from z2 order by x, s, y limit 3", "select t from z2 order by x, s, t limit 3"}},
			{"select t from (select x, y, s, t from z2) order by x, s limit 3", bodies + "y too; t does in place of y", "3", []string{"select t from (select x, y, s, t from z2) order by x, s, t limit 3"}},
			// A name that needs the alias of the body is the only one that asks for it.
			{"select x as v, w as x from (select x, y, x + y as w from z) order by v limit 2", bodies + "y too", "2", []string{"select x as v, w as x from (select x, y, x + y as w from z) order by v, y limit 2"}},
			{"select x as v, w as y from (select x, y, x + y as w from z) order by v limit 2", bodies + "x.y too, with x as the alias of the subquery", "2", []string{"select x as v, w as y from (select x, y, x + y as w from z) as x order by v, x.y limit 2"}},
			// Each table needs a set of its own.
			{"select u.k from u left join v on v.u = u.k limit 3", join + "u.k, v.k; u.email, which is unique and NOT NULL, does in place of u.k; v.code, which is unique and NOT NULL, does in place of v.k", "3", []string{"select u.k from u left join v on v.u = u.k order by u.k, v.k limit 3", "select u.k from u left join v on v.u = u.k order by u.email, v.k limit 3", "select u.k from u left join v on v.u = u.k order by u.k, v.code limit 3", "select u.k from u left join v on v.u = u.k order by u.email, v.code limit 3"}},
			{"select row_number() over (order by u.a) from u join v on v.u = u.k", number + "u.k, v.k to the ORDER BY of its window; u.email, which is unique and NOT NULL, does in place of u.k; v.code, which is unique and NOT NULL, does in place of v.k", "row", []string{"select row_number() over (order by u.a, u.email, v.k) from u join v on v.u = u.k", "select row_number() over (order by u.a, u.k, v.code) from u join v on v.u = u.k"}},
			{"select a from (select u.a, u.k as uk, u.email as e, v.k as vk, v.code as c from u join v on v.u = u.k) order by a limit 3", bodies + "uk, vk too; e does in place of uk; c does in place of vk", "3", []string{"select a from (select u.a, u.k as uk, u.email as e, v.k as vk, v.code as c from u join v on v.u = u.k) order by a, e, vk limit 3", "select a from (select u.a, u.k as uk, u.email as e, v.k as vk, v.code as c from u join v on v.u = u.k) order by a, uk, c limit 3"}},
			{"select k from v where u = (select k from u order by n limit 1)", tied + null, "1", []string{"select k from v where u = (select k from u order by n, k limit 1)"}},
			{"select k from v where u in (select k from u order by n limit 1)", tied + null, "1", []string{"select k from v where u in (select k from u order by n, email limit 1)"}},
			// A correlated subquery names each column with its table.
			{"select k from v where 2 = (select k from u where b <> v.u order by n limit 1) order by k", columns + "u to the ORDER BY, such as its primary key u.k; u.email, which is unique and NOT NULL, does in place of u.k; u.n is unique too, but several rows can have NULL there", "1", []string{"select k from v where 2 = (select k from u where b <> v.u order by n, k limit 1) order by k", "select k from v where 2 = (select k from u where b <> v.u order by n, email limit 1) order by k"}},
			{"update u set c = 90 where k in (select k from u order by n limit 1)", tied + null, "1", []string{"update u set c = 90 where k in (select k from u order by n, k limit 1)"}},
			{"delete from v where u = (select k from u order by a limit 1)", tied, "1", []string{"delete from v where u = (select k from u order by a, b limit 1)"}},
			{"select distinct n, email from u order by n limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add email to the ORDER BY", "2", []string{"select distinct n, email from u order by n, email limit 2"}},
			{"select distinct n, c from u order by n limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add c to the ORDER BY", "2", []string{"select distinct n, c from u order by n, c limit 2"}},
			{"select a from (select a, n, email from u) order by n limit 2", bodies + "email too" + tie, "2", []string{"select a from (select a, n, email from u) order by n, email limit 2"}},
			{"select a from (select a, n, k, email from u) order by n limit 2", bodies + "k too; email does in place of k" + tie, "2", []string{"select a from (select a, n, k, email from u) order by n, k limit 2", "select a from (select a, n, k, email from u) order by email limit 2"}},
			{"select a from (select a, b from u) order by a limit 2", bodies + "b too", "2", []string{"select a from (select a, b from u) order by a, b limit 2"}},
			// The list shows one column of the set alone.
			{"select a from (select a, c from u) order by a limit 2", strings.TrimSuffix(bodies, "order by ") + "add k to its list, and order by it too", "2", []string{"select a from (select a, c, k from u) order by a, k limit 2"}},
			{"select n, row_number() over (order by n) from u", number + "k to the ORDER BY of its window; " + email + null, "row", []string{"select n, row_number() over (order by n, k) from u", "select n, row_number() over (order by n, email) from u"}},
			{"select n, row_number() over (partition by c order by a) from u", number + "k to the ORDER BY of its window; " + email, "row", []string{"select n, row_number() over (partition by c order by a, email) from u"}},
			{"select row_number() over (order by u.email) from u join v on v.u = u.k", number + "v.k to the ORDER BY of its window; v.code, which is unique and NOT NULL, does in place of v.k", "row", []string{"select row_number() over (order by u.email, v.code) from u join v on v.u = u.k"}},
			{"select row_number() over (order by n) from (select n, email, count(*) over () as c from u)", "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; order its window by email too" + tie, "row", []string{"select row_number() over (order by n, email) from (select n, email, count(*) over () as c from u)"}},
			// The groups of a GROUP BY and the rows of a compound have rules of their own.
			{"select email, count(*) from u group by email, n order by email limit 2", "LIMIT without ORDER BY on every GROUP BY column", "2", []string{"select email, count(*) from u group by email, n order by email, n limit 2"}},
		} {
			t.Run(c.src, func(t *testing.T) {
				d.t = t
				d.refused(c.what, c.at, c.src, c.advice...)
				for _, a := range c.advice {
					if strings.HasPrefix(a, "select") && !strings.HasPrefix(a, "select n, row") && !strings.HasPrefix(a, "select row") {
						d.draws(!strings.Contains(a, "where u"), a)
					}
				}
			})
		}
	})

	t.Run("should refuse a statement once the unique index that its order needs is dropped, and take it again with a roll back", func(t *testing.T) {
		d := newDuo(t, 0, tables...)
		statements := []string{
			"select k from v order by code limit 3",
			"select u.k from u join v on v.u = u.k order by u.email, v.code limit 3",
			"select k from u where k in (select u from v order by code limit 2)",
			"select k, (select v.k from v where v.u = u.k order by code limit 1) from u",
			"select k, row_number() over (order by code) from v",
			"select u from (select u, code from v) order by code limit 2",
			"select distinct u, code from v order by code, u limit 2",
			"select distinct u, code, w from v order by code limit 2",
			"update v set u = u where u in (select u from v order by code limit 2)",
		}
		runs := func(ok bool) {
			t.Helper()
			for n, src := range statements {
				got := d.run(src).got
				// A DISTINCT that is ordered by every column needs no index.
				if ok || n == 6 {
					is.Equal(t, "", got.err, src, got.message)
					continue
				}
				is.Equal(t, "not supported", got.err, src)
				is.True(t, !strings.Contains(got.message, "code, which is unique"), got.message)
			}
		}
		runs(true)
		d.begin()
		d.run("drop index v_code").ok()
		runs(false)
		d.run("create unique index v_code on v (code)").ok()
		runs(true)
		d.run("drop index v_code").ok()
		// An index that is not unique does not do, nor does one of more columns that the order lacks.
		d.run("create index v_code on v (code)").ok()
		runs(false)
		d.end(false)
		runs(true)
		d.begin()
		d.run("drop index v_code").ok()
		d.run("create unique index v_code on v (code, u, w)").ok()
		d.end(true)
		runs(false)
		d.i.restart(true, engine.Options{})
		runs(false)
		d.run("drop index v_code").ok()
		d.run("create unique index another on v (code)").ok()
		runs(true)
		d.i.restart(false, engine.Options{})
		runs(true)
		d.same()
	})

	t.Run("should say in the event which unique indexes the order needs, also where another key delivers it", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range tables {
			is.Equal(t, "", i.exec(src).err, src)
		}
		var ran []string
		var needs [][]string
		for _, c := range []struct{ src, unique string }{
			{"select k from u order by email limit 3", "sqlite_autoindex_u_2"},
			{"select k from u where c = 3 order by a, b limit 3", "sqlite_autoindex_u_4"},
			{"select k from u order by k, email limit 3", ""},
			{"select k from u order by email", ""},
			{"select k from u order by n", ""},
			{"select u.k from u join v on v.u = u.k order by u.email, v.code limit 3", "sqlite_autoindex_u_2,v_code"},
			{"select k from u where k in (select u from v order by code limit 2) order by email limit 2", "sqlite_autoindex_u_2,v_code"},
			{"select x.k from u as x join u as y on y.k = x.k order by x.email, y.email limit 2", "sqlite_autoindex_u_2"},
			{"select k from u where k in (select v.u from v where v.k > u.n order by code limit 1)", "v_code"},
			{"select k, (select v.k from v where v.u = u.k order by code limit 1) from u order by email limit 3", "sqlite_autoindex_u_2,v_code"},
			{"update v set w = w where u in (select k from u where a <= v.k order by email limit 1)", "sqlite_autoindex_u_2"},
			{"select k, row_number() over (order by code) from v", "v_code"},
			{"select u from (select u, code from v) order by code limit 2", "v_code"},
			{"select distinct u, code from v order by code limit 2", "v_code"},
			{"select distinct u, code from v order by code, u limit 2", ""},
			{"update v set u = u where u in (select u from v order by code limit 2)", "v_code"},
			// Without one of two sets, the other does.
			{"select k from u order by email, a, b limit 3", ""},
			{"select * from z order by y, s, x limit 3", ""},
			{"select v.k from u join v on v.u = u.k order by v.code, v.k, u.email limit 3", "sqlite_autoindex_u_2"},
			{"select k, row_number() over (order by k) as rn from v order by rn, code limit 2", ""},
			{"select k, row_number() over (order by code) as rn from v order by rn, code limit 2", "v_code"},
			// A DISTINCT is told apart by every column that it lists, too.
			{"select u from (select distinct u, code from v) order by code limit 2", "v_code"},
			{"select u from (select distinct u, code from v) order by code, u limit 2", ""},
			{"select u from (select code, u from (select distinct u, code from v)) order by code, u limit 2", ""},
			{"select u from (select u, code, count(*) over () as c from (select distinct u, code from v)) order by code, u limit 2", ""},
			{"select u, row_number() over (order by code, u) from (select distinct u, code from v)", ""},
			{"select distinct code, u, u + 1 as n from (select distinct code, u from v) order by code, u limit 2", ""},
			{"select distinct code, u, u + 1 as n from (select distinct code, u from v) order by code limit 2", "v_code"},
			{"select distinct code, u from (select code, u from v) order by code limit 2", "v_code"},
			{"select code from (select distinct code, u, u + 1 as n from (select distinct code, u from v)) order by code, u limit 2", ""},
			{"select distinct code, lower(code) as x from (select code from v) order by code limit 1", "v_code"},
			{"select distinct code, u from (select code, u from v) order by u, code limit 2", ""},
			{"select w from (select w, code from v order by code limit 3) union all select t from (select t, s, y from z order by s, y limit 2) order by 1 limit 4", "v_code,z_s"},
		} {
			if strings.HasPrefix(c.src, "select") {
				is.Equal(t, "", i.query(c.src).err, c.src)
			} else {
				is.Equal(t, "", i.exec(c.src).err, c.src)
			}
			ev, _ := h.last(t)
			is.Equal(t, c.unique, ev[engine.AttrOrderUnique], c.src)
			ran = append(ran, c.src)
			needs = append(needs, strings.Split(c.unique, ","))
		}

		// One that another order has refused already needs none.
		for _, src := range []string{"select u from v where u in (select u from v order by code limit 2) order by w limit 1", "select rn from (select k, row_number() over (order by code) as rn from v) order by rn limit 1"} {
			is.Equal(t, "not supported", i.query(src).err, src)
			ev, _ := h.last(t)
			is.Equal(t, "", ev[engine.AttrOrderUnique], src)
		}

		// A statement is refused without each index that its event names, and runs without any other. The join looks
		// up by v_u once v_w is gone.
		is.Equal(t, "", i.exec("create index v_u on v (u)").err)
		for name, columns := range map[string]string{"v_code": "v (code)", "v_w": "v (u, w)", "z_s": "z (y, s)"} {
			is.Equal(t, "", i.exec("drop index "+name).err)
			for n, src := range ran {
				got := i.exec(src)
				if strings.HasPrefix(src, "select") {
					got = i.query(src)
				}
				is.Equal(t, map[bool]string{true: "not supported"}[slices.Contains(needs[n], name)], got.err, name+": "+src)
			}
			is.Equal(t, "", i.exec("create unique index "+name+" on "+columns).err)
		}
	})
}
