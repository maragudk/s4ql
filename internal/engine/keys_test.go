package engine_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// keyTables holds the tables of the tests of primary keys of several columns: m with the key (b, a), in
// another order than the columns, l with the key (a, b, c), and s with the key k alone.
func keyTables(t *testing.T) *duo {
	t.Helper()
	return newDuo(t, 0,
		"create table m (a int not null, v text, b text, w int, primary key (b, a)) strict, without rowid",
		"create table l (a int, b int, c int, x int not null, primary key (a, b, c)) strict, without rowid",
		"create table s (k int primary key, m text, n int) strict, without rowid",
		"insert into m values (1, 'p', 'x', 1), (2, 'q', 'x', 2), (3, null, 'x', 1), (1, 'r', 'y', null), (2, 's', 'y', 5), (0, 't', '', 3)",
		"insert into l values (1, 1, 1, 7), (1, 1, 2, 6), (1, 2, 1, 5), (1, 3, 9, 4), (2, 1, 1, 3), (2, 2, 2, 7), (3, 1, 4, 1)",
		"insert into s values (1, 'x', 1), (2, 'x', 2), (3, 'y', 2), (4, 'z', 9), (5, null, 1), (6, 'y', null)")
}

// draws runs the query src with args on the engine in every draw of its directions, by the access of
// the rules, by a scan of every row, and sorted, and requires SQLite's answer: the rows in SQLite's
// order if ordered, and else as a multiset.
func (d *duo) draws(ordered bool, src string, args ...any) {
	d.t.Helper()
	want := d.o.runAsWritten(d.t, src, args...)
	for _, path := range []engine.Path{{}, {Full: true}, {Sort: true}} {
		d.i.e.SetPath(path)
		for _, draw := range joinDraws {
			d.i.e.SetSeed(draw.seed)
			got := d.i.queryValues(src, values(args))
			what := fmt.Sprintf("%v by %+v from the seed %v: %v", src, path, draw.seed, got.message)
			is.Equal(d.t, want.String(), got.String(), what)
			if ordered {
				is.EqualSlice(d.t, want.rows, got.rows, what)
			}
		}
	}
	d.i.e.SetPath(engine.Path{})
}

// refused requires that the engine refuses src with the message what, at a token that starts with at,
// and that advice, what the message says to write, runs and gives what SQLite gives for it.
func (d *duo) refused(what, at, src string, advice ...string) {
	d.t.Helper()
	is.Equal(d.t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, strings.LastIndex(src, at)), d.run(src).got.message, src)
	for _, a := range advice {
		d.run(a).ok()
	}
	d.same()
}

func TestEngine_createTableWithKeyOfSeveralColumns(t *testing.T) {
	t.Run("should store the key in its own order, and have it after a replay and a restart on the same cache", func(t *testing.T) {
		d := keyTables(t)
		var keys []string
		for _, c := range readLog(d.i.store) {
			for _, ch := range c.changes {
				if ct := ch.GetCreateTable(); ct != nil {
					keys = append(keys, fmt.Sprint(ct.GetTable(), ct.GetPrimaryKey()))
					for _, i := range ct.GetPrimaryKey() {
						is.True(t, !ct.GetColumns()[i].GetNullable(), "a column of the key does not take NULL")
					}
				}
			}
		}
		is.EqualSlice(t, []string{"m[2 0]", "l[0 1 2]", "s[0]"}, keys)
		d.same()
		for n, empty := range []bool{true, false} {
			d.i.restart(empty, engine.Options{})
			d.same()
			d.run(fmt.Sprintf("insert into m (a, b) values (%v, 'z')", n)).ok()
			d.run(fmt.Sprintf("insert into m (a, b) values (%v, 'z')", n)).is("19/1555: UNIQUE constraint failed: m.b, m.a")
			d.run("update m set a = a + 10 where b = 'z' and a < 10").ok()
			d.run("delete from m where b = 'x' and a = " + fmt.Sprint(n+1)).ok()
			d.same()
		}
	})

	t.Run("should declare the same table with one column in the table constraint as with PRIMARY KEY on the column", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (a int, k int, primary key (k)) strict, without rowid", "create table u (a int, k int primary key) strict, without rowid")
		log := readLog(d.i.store)
		first, second := log[0].changes[0].GetCreateTable(), log[1].changes[0].GetCreateTable()
		is.Equal(t, fmt.Sprint(first.GetColumns()), fmt.Sprint(second.GetColumns()))
		is.EqualSlice(t, first.GetPrimaryKey(), second.GetPrimaryKey())
		d.run("insert into t values (1, null)").is("19/1299: NOT NULL constraint failed: t.k")
		d.run("insert into t values (1, 2)").ok()
		d.run("insert into t values (3, 2)").is("19/1555: UNIQUE constraint failed: t.k")
		d.same()
	})

	t.Run("should give SQLite's errors of the columns in its order, with their offsets", func(t *testing.T) {
		for _, test := range []struct{ src, want string }{
			{"create table t (a int, primary key (a, zz, yy)) strict, without rowid", "1/1: no such column: zz"},
			{`create table t (a int, primary key ("z z", a)) strict, without rowid`, `1/1: no such column: "z z" - should this be a string literal in single-quotes?`},
			{"create table t (a int, A text, primary key (zz)) strict, without rowid", "1/1: duplicate column name: A"},
			{"create table t (a int default (b), primary key (zz)) strict, without rowid", "1/1: default value of column [a] is not constant"},
			{"create table u (a int, primary key (zz)) strict, without rowid", "1/1: table u already exists"},
			{"create table if not exists u (a int, primary key (zz)) strict, without rowid", ""},
			{"create table t (a int, b int, primary key (B, a)) strict, without rowid", ""},
		} {
			pin(t, []string{"create table u (k int primary key) strict, without rowid"}, test.src, test.want)
		}
	})

	t.Run("should hold a key of 250 columns", func(t *testing.T) {
		var columns, key, row []string
		for i := range 250 {
			columns = append(columns, fmt.Sprintf("c%v int", i))
			key = append(key, fmt.Sprint("c", 249-i))
			row = append(row, "0")
		}
		d := newDuo(t, 0, fmt.Sprintf("create table t (%v, v text, primary key (%v)) strict, without rowid", strings.Join(columns, ", "), strings.Join(key, ", ")))
		insert := "insert into t values (%v, 'a') on conflict (" + strings.Join(key, ", ") + ") do update set v = v || excluded.v"
		for _, first := range []string{"0", "1", "0"} {
			row[0] = first
			d.run(fmt.Sprintf(insert, strings.Join(row, ", "))).ok()
		}
		d.run("update t set c249 = 5 where c0 = 1").ok()
		d.same()
		d.draws(true, "select c0, c249, v from t order by "+strings.Join(key, ", "))
		d.draws(true, "select c0, c249, v from t order by v, "+strings.Join(key, " desc, ")+" desc")
		d.draws(true, "select x.c0, y.v from t x join t y on y."+strings.Join(key, " = x.c0 and y.")+" = x.c0 order by x."+strings.Join(key, ", x."))
	})

	t.Run("should refuse the clauses of a key that it does not take, and run what the message says to write", func(t *testing.T) {
		d := keyTables(t)
		d.refused("DESC in a PRIMARY KEY; leave it out, since ORDER BY with DESC on every column reads the key backward, and create an index for an order of mixed directions", "desc",
			"create table d (a int, b int, v int, primary key (a desc, b)) strict, without rowid",
			"create table d (a int, b int, v int, primary key (a, b)) strict, without rowid", "insert into d values (1, 1, 1), (1, 2, 2), (2, 1, 3)", "create index db on d (b desc, a)")
		access, ok := engine.PathAccessOf("select v from d order by a desc, b desc", d.table("d"), nil, nil, engine.Path{})
		is.True(t, ok && access.Delivered && access.Backward, "the key delivers the order that the message names")
		d.draws(true, "select * from d order by a desc, b desc")
		d.draws(true, "select a, b from d order by b desc, a")
		d.refused("ASC in a PRIMARY KEY; leave it out, since it changes nothing", "asc",
			"create table e (a int, b int, primary key (a asc, b)) strict, without rowid", "create table e (a int, b int, primary key (a, b)) strict, without rowid")
		d.refused("column named twice in a PRIMARY KEY; name it once", "A",
			"create table f (a int, b int, primary key (a, b, A)) strict, without rowid", "create table f (a int, b int, primary key (a, b)) strict, without rowid")
		d.refused("CONSTRAINT name of a PRIMARY KEY; leave it out, since a name changes nothing", ", constraint",
			"create table g (a int, b int, constraint pk primary key (a, b)) strict, without rowid", "create table g (a int, b int, primary key (a, b)) strict, without rowid")
		d.refused("ON CONFLICT IGNORE in a PRIMARY KEY; leave it out, and write ON CONFLICT (key) DO NOTHING in the INSERT", "on conflict",
			"create table h (a int, b int, primary key (a, b) on conflict ignore) strict, without rowid", "create table h (a int, b int, primary key (a, b)) strict, without rowid",
			"insert into h values (1, 1)", "insert into h values (1, 1) on conflict (a, b) do nothing")
		d.refused("ON CONFLICT REPLACE in a PRIMARY KEY; leave it out, and in the INSERT write ON CONFLICT (key) DO UPDATE SET, and set every column of the table other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL", "on conflict",
			"create table o (a int, b int, v int, primary key (a, b) on conflict replace) strict, without rowid", "create table o (a int, b int, v int, primary key (a, b)) strict, without rowid",
			"insert into o values (1, 1, 1)", "insert into o values (1, 1, 2) on conflict (a, b) do update set v = excluded.v")
		d.refused("ON CONFLICT REPLACE in a PRIMARY KEY; leave it out, and in the INSERT write ON CONFLICT (key) DO UPDATE SET, and set every column of the table other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL", "on conflict",
			"create table l2 (a int, b int, primary key (a, b) on conflict replace) strict, without rowid", "create table l2 (a int, b int, primary key (a, b)) strict, without rowid",
			"insert into l2 values (1, 1)", "insert into l2 values (1, 1) on conflict (a, b) do nothing")
		// The clause of the key says nothing of the other unique columns, which fail as without it.
		d.refused("ON CONFLICT REPLACE in a PRIMARY KEY; leave it out, and in the INSERT write ON CONFLICT (key) DO UPDATE SET, and set every column of the table other than the key to its excluded.column, or DO NOTHING if there is no other column, and before it, for one row at a time and in the same transaction, delete the rows that reference the row ON DELETE CASCADE, and set the columns of those that do ON DELETE SET NULL to NULL", "on conflict",
			"create table o2 (a int, b int, u int unique, primary key (a, b) on conflict replace) strict, without rowid", "create table o2 (a int, b int, u int unique, primary key (a, b)) strict, without rowid",
			"insert into o2 values (1, 1, 10), (2, 2, 20)")
		is.Equal(t, "19/2067: UNIQUE constraint failed: o2.u", d.run("insert into o2 values (1, 1, 20) on conflict (a, b) do update set u = excluded.u").got.err)
		d.refused("ON CONFLICT ABORT in a PRIMARY KEY; leave it out, since it changes nothing", "on conflict",
			"create table u (a int, b int, primary key (a, b) on conflict abort) strict, without rowid", "create table u (a int, b int, primary key (a, b)) strict, without rowid")
		d.refused("ON CONFLICT FAIL in a PRIMARY KEY; leave it out, and if no row references a later one of the INSERT, insert each row in a statement of its own, in one transaction, with each value that a row or a default computes from the current time given as an argument, all from one reading of the clock, and stop at the first error, and then commit if it is of the key, which keeps the rows before it, and roll back for any other error", "on conflict",
			"create table w (a int, b int, primary key (a, b) on conflict fail) strict, without rowid", "create table w (a int, b int, primary key (a, b)) strict, without rowid", "insert into w values (1, 1)")
		d.run("insert into w values (1, 1)").is("19/1555: UNIQUE constraint failed: w.a, w.b")
		d.refused("ON CONFLICT ROLLBACK in a PRIMARY KEY; leave it out, and roll the transaction back when an INSERT or UPDATE fails for the key", "on conflict",
			"create table x (a int, b int, primary key (a, b) on conflict rollback) strict, without rowid", "create table x (a int, b int, primary key (a, b)) strict, without rowid", "insert into x values (1, 1)")
		d.run("insert into x values (1, 1)").is("19/1555: UNIQUE constraint failed: x.a, x.b")
		d.refused("COLLATE NOCASE in a PRIMARY KEY; leave it out, and write lower(?) for every value of the column, with the text as written in another column if you need it", "a collate",
			"create table z (a text, b int, name text, primary key (a collate nocase, b)) strict, without rowid", "create table z (a text, b int, name text, primary key (a, b)) strict, without rowid",
			"insert into z values (lower('AbC'), 1, 'AbC')", "select name from z where a = lower('ABC') and b = 1", "update z set a = lower('AbD') where a = lower('ABC')",
			"insert into z values (lower('ABD'), 1, 'ABD') on conflict (a, b) do update set name = excluded.name")
		d.run("insert into z values (lower('aBd'), 1, null)").is("19/1555: UNIQUE constraint failed: z.a, z.b")
		d.refused("TRUE or FALSE in a PRIMARY KEY; write a column of that name in double quotes", "true",
			`create table y ("true" int, b int, primary key (true, b)) strict, without rowid`, `create table y ("true" int, b int, primary key ("true", b)) strict, without rowid`)
		d.refused("parentheses around a column of a PRIMARY KEY; write the name without them", "(b)",
			"create table p (a int, b int, primary key (a, (b))) strict, without rowid", "create table p (a int, b int, primary key (a, b)) strict, without rowid")
		d.refused("single-quoted name in a PRIMARY KEY; write it bare or in double quotes", "'b'",
			"create table q (a int, b int, primary key (a, 'b')) strict, without rowid", `create table q (a int, b int, primary key (a, "b")) strict, without rowid`)
		d.refused("COLLATE BINARY in a PRIMARY KEY; leave it out, since it changes nothing", "a collate",
			"create table r (a text, b int, primary key (a collate binary, b)) strict, without rowid", "create table r (a text, b int, primary key (a, b)) strict, without rowid")
		d.refused("second PRIMARY KEY; write one after the columns, with every column of the key, as in PRIMARY KEY (a, b)", "primary",
			"create table i (a int primary key, b int primary key) strict, without rowid", "create table i (a int, b int, primary key (a, b)) strict, without rowid")
	})
}

// table is the declaration of the table of the name in the log of the engine.
func (d *duo) table(name string) *s4qlpb.CreateTable {
	for _, c := range readLog(d.i.store) {
		for _, ch := range c.changes {
			if ct := ch.GetCreateTable(); ct != nil && ct.GetTable() == name {
				return ct
			}
		}
	}
	d.t.Fatal("no table " + name)
	return nil
}

func TestEngine_insertWithKeyOfSeveralColumns(t *testing.T) {
	steps := []struct{ src, want string }{
		{"insert into m values (3, 'n', 'y', 1)", ""},
		{"insert into m values (3, 'n', 'x', 1)", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into m (v, a) values ('n', 1)", "19/1299: NOT NULL constraint failed: m.b"},
		{"insert into m (v) values ('n')", "19/1299: NOT NULL constraint failed: m.a"},
		{"insert into m (b) values (null)", "19/1299: NOT NULL constraint failed: m.a"},
		{"insert into l values (null, null, null, null)", "19/1299: NOT NULL constraint failed: l.a"},
		{"insert into l values (1, 1, null, 1)", "19/1299: NOT NULL constraint failed: l.c"},
		{"insert into l values (1, 1, 1, null)", "19/1299: NOT NULL constraint failed: l.x"},
		{"insert into l values (9, 1, 1, 1), (9, 1, 2, 1), (9, 2, 1, 1)", ""},
		{"insert into l values (8, 1, 1, 1), (8, 1, 2, 1), (8, 1, 1, 2)", "19/1555: UNIQUE constraint failed: l.a, l.b, l.c"},
		{"insert into l values (8, 1, 1, 1), (8, null, 2, 1), (8, 1, 1, 2)", "19/1299: NOT NULL constraint failed: l.b"},
		{"insert into l (c, b, a, x) values (3, 3, 3, 1) returning c, a", ""},
		{"insert into L (C, b, a, x) values (3, 3, 3, 1)", "19/1555: UNIQUE constraint failed: l.a, l.b, l.c"},
	}
	d := keyTables(t)
	for _, s := range steps {
		d.run(s.src).is(s.want)
		d.same()
	}

	t.Run("should name the columns of the key as the table declares them", func(t *testing.T) {
		d := newDuo(t, 0, `create table "T t" ("b c" int, A int, primary key (a, "B C")) strict, without rowid`, `insert into "t T" values (1, 2)`)
		d.run(`insert into "T t" (a, "b c") values (2, 1)`).is("19/1555: UNIQUE constraint failed: T t.A, T t.b c")
	})
}

func TestEngine_computedKeyOfSeveralColumns(t *testing.T) {
	const update = " do update set v = coalesce(v, '-') || excluded.b, w = excluded.a + excluded.w"
	for _, c := range []struct {
		src  string
		args []any
		want string
	}{
		{"insert into m (a, b, w) values (?, lower(?), ?)", []any{int64(4), "X", int64(1)}, ""},
		{"insert into m (a, b, w) values (?, lower(?), ?)", []any{int64(3), "X", int64(1)}, "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into m (a, b) values (unixepoch(), ?)", []any{"x"}, ""},
		{"insert into m (a, b) values (unixepoch() - 3, ?)", []any{"x"}, "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into l values (unixepoch(), ? + 1, 1, 1), (unixepoch(), 2, ? * 1, 1)", []any{int64(1), int64(2)}, ""},
		// Two rows of the statement have one key only once both are computed, and the rows before stay out.
		{"insert into m (a, b) values (8, lower('Q')), (4 + 4, 'q' || ''), (9, 'q')", nil, "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"insert into l values (?, 5, 5, 0), (6 - 1, 5, ? + 1, 0), (5, coalesce(null, 5), 5, 0)", []any{int64(5), int64(5)}, "19/1555: UNIQUE constraint failed: l.a, l.b, l.c"},
		{"insert into m (a, b) values (1, nullif(?, 'x'))", []any{"x"}, "19/1299: NOT NULL constraint failed: m.b"},
		{"insert into m (a, b, w) values (?, lower(?), ? + 1) on conflict (a, b)" + update, []any{int64(1), "X", int64(1)}, ""},
		{"insert into m (a, b, w) values (?, lower(?), ? + 1) on conflict (b, a)" + update + " where excluded.b = 'x' and excluded.a < 2 and w = 1", []any{int64(1), "X", int64(1)}, ""},
		{"insert into m (a, b, w) values (?, lower(?), ? + 1) on conflict (b, a)" + update + " where excluded.b = 'X'", []any{int64(1), "X", int64(1)}, ""},
		{"insert into m (a, b, w) values (0 + 1, 'x' || '', 5), (7, lower('Z'), 5), (8 - 1, 'z', 6), (unixepoch(), lower('Z'), 7) on conflict (a, b)" + update, nil, ""},
		{"insert into m (a, b, w) values (7, lower('Z'), 5), (8 - 1, 'z', 6), (1, lower('X'), 7), (7, 'y', 8) on conflict (a, b) do nothing", nil, ""},
	} {
		t.Run(fmt.Sprintf("should give SQLite's answer, count, and rows, also after a replay, for %v with %v", c.src, c.args), func(t *testing.T) {
			for _, returning := range []string{"", " returning b, a, w, b || '-' || coalesce(v, '') as bv, a * 10 + coalesce(w, 0), m.a > 6"} {
				d := keyTables(t)
				d.setClock(time.Unix(6, 0).UTC())
				if returning == "" || strings.HasPrefix(c.src, "insert into l ") {
					d.run(c.src, c.args...).is(c.want)
				} else {
					src := c.src + returning
					want, got := d.o.runAsWritten(t, src, c.args...), d.i.queryValues(src, values(c.args))
					is.Equal(t, c.want, got.err, src)
					is.Equal(t, want.String(), got.String(), src)
				}
				state := d.same()
				for _, empty := range []bool{true, false} {
					d.i.restart(empty, engine.Options{})
					is.Equal(t, state, d.i.state(), "after a replay")
				}
			}
		})
	}

	t.Run("should fail for an error in the value of any column of the key, and write no row", func(t *testing.T) {
		d := keyTables(t)
		before := d.same()
		for _, s := range []struct{ src, want string }{
			{"insert into m (a, b) values (7, 'x'), (9223372036854775807 + 1, 'x')", "s4ql: integer overflow in + (at offset 39)"},
			{"insert into l values (7, 7, 7, 7), (7, 7, 1 / (1 - 1), 7) on conflict (a, b, c) do nothing", "s4ql: division by zero in / (at offset 42)"},
		} {
			is.Equal(t, s.want, d.i.execValues(s.src, nil).message, s.src)
			is.Equal(t, before, d.i.state(), s.src)
		}
	})
}

func TestEngine_changeWithKeyOfSeveralColumns(t *testing.T) {
	setup := []string{
		"create table t (a int, v text, b int, c int not null, primary key (b, a)) strict, without rowid",
		"insert into t values (1, 'p', 1, 0), (2, 'q', 1, 1), (3, 'r', 1, 2), (1, 's', 2, 3), (2, 't', 2, 4), (1, 'u', 3, 5)",
		"create index tc on t (c)",
	}
	for _, c := range []struct{ src, want string }{
		{"update t set v = 'z' where b = 1 and a = 2", ""},
		{"update t set v = 'z' where a = 1", ""},
		{"update t set v = 'z' where b = 1", ""},
		{"update t set v = 'z' where b = 1 and a > 1", ""},
		{"update t set v = 'z' where b >= 2 and a = 1", ""},
		{"update t set a = 9 where b = 1 and a = 2", ""},
		{"update t set b = 9 where b = 1 and a = 2", ""},
		{"update t set a = 9, b = 9 where b = 1 and a = 2", ""},
		{"update t set a = 2, b = 1 where b = 1 and a = 2", ""},
		{"update t set a = b, b = a", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set a = b, b = a where a = 3", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set a = b, b = a where b = 2", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set a = b + 4, b = a where b < 3", ""},
		{"update t set a = 3 where b = 1 and a = 2", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set b = b + 10", ""},
		{"update t set b = b + 1", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set b = b - 1", ""},
		{"update t set a = a + 1", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set a = a - 1", ""},
		{"update t set a = 0 - a", ""},
		{"update t set b = 7 where b = 2", ""},
		{"update t set a = 7 where b = 2", "19/1555: UNIQUE constraint failed: t.b, t.a"},
		{"update t set a = null", "19/1299: NOT NULL constraint failed: t.a"},
		{"update t set b = null, a = null", "19/1299: NOT NULL constraint failed: t.a"},
		{"update t set c = null, b = 1", "19/1299: NOT NULL constraint failed: t.c"},
		{"update t set b = 2, c = null where a = 1 and b = 1", "19/1299: NOT NULL constraint failed: t.c"},
		{"update t set b = 5 where c >= 4", ""},
		{"update t set b = 5, a = c where c in (0, 3, 5)", ""},
		{"delete from t where b = 1 and a = 2", ""},
		{"delete from t where b = 1", ""},
		{"delete from t where a = 1", ""},
		{"delete from t where b = 1 and a < 3", ""},
		{"delete from t where b in (1, 3) and a = 1", ""},
		{"delete from t where (b = 1 and a = 1) or (b = 2 and a = 2)", ""},
		{"delete from t", ""},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) {
			w := newChangeTrio(t, 0, setup...)
			is.Equal(t, c.want, w.run(c.src).err)
			// A second change reads the rows that the first one left, also by the index.
			w.run("update t set v = v || 'w' where c >= 2")
			for _, i := range []*instance{w.byKey, w.all} {
				i.restart(true, engine.Options{})
				is.Equal(t, w.o.state(t), i.state(), "after a replay")
			}
		})
	}
}

func TestEngine_returningWithKeyOfSeveralColumns(t *testing.T) {
	const list = " returning *, a, b, b || lower(coalesce(v, '')) || b as text, a + 1, case when m.b = 'x' then m.a else -1 end, a in (1, 7)"
	for _, c := range []struct{ src, want string }{
		{"update m set a = a + 10 where b = 'x'", ""},
		{"update m set a = a + 1 where b = 'y' and a > 1", ""},
		{"update m set b = b || 'z', a = 0 - a", ""},
		{"update m set b = lower('Z'), w = a where a = 1 and b = 'y'", ""},
		{"update m set b = 'x' where a = 0", ""},
		{"update m set a = 7", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"update m set b = 'x' where b = 'y'", "19/1555: UNIQUE constraint failed: m.b, m.a"},
		{"update m set b = nullif(b, 'y') where a = 1", "19/1299: NOT NULL constraint failed: m.b"},
		{"delete from m where b = 'x' and a >= 2", ""},
		{"delete from m where b in ('x', 'y') and a = 1", ""},
	} {
		t.Run("should give SQLite's rows, of the new key for an update and of the old one for a delete, for "+c.src, func(t *testing.T) {
			d := keyTables(t)
			src := c.src + list
			want, got := d.o.runAsWritten(t, src), d.i.queryValues(src, nil)
			is.Equal(t, c.want, got.err, src)
			is.Equal(t, want.String(), got.String(), src)
			state := d.same()
			d.i.restart(true, engine.Options{})
			is.Equal(t, state, d.i.state(), "after a replay")
		})
	}
}

func TestEngine_upsertWithKeyOfSeveralColumns(t *testing.T) {
	const update = " do update set v = coalesce(v, '-') || excluded.v, w = excluded.a"
	for _, c := range []struct{ src, want string }{
		{"insert into m values (1, 'n', 'x', 9) on conflict (b, a)" + update, ""},
		{"insert into m values (1, 'n', 'x', 9) on conflict (a, b)" + update, ""},
		{"insert into m values (1, 'n', 'x', 9) on conflict (A, \"B\") do nothing", ""},
		{"insert into m values (1, 'n', 'q', 9) on conflict (a, b)" + update, ""},
		{"insert into m values (7, 'n', 'x', 9) on conflict (a, b)" + update, ""},
		{"insert into m values (7, 'n', 'x', 9), (7, 'o', 'x', 9), (7, 'p', 'z', 9), (3, 'q', 'x', 9) on conflict (a, b)" + update, ""},
		{"insert into m values (1, 'n', 'x', 9) on conflict (a, b)" + update + " where w = 2", ""},
		{"insert into m values (1, 'n', 'x', 9), (2, 'n', 'x', 9) on conflict (a, b)" + update + " where w < 2 and v > excluded.v", ""},
		{"insert into m values (1, 'n', 'x', 9) on conflict (b)" + update, "1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
		{"insert into m values (1, 'n', 'x', 9) on conflict (a) do nothing", "1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
		{"insert into m values (1, 'n', 'x', 9) on conflict (a, v) do nothing", "1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
		{"insert into m values (1, 'n', 'x', 9) on conflict (a, b, v) do nothing", "1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"},
		{"insert into m values (1, 'n', 'x', 9) on conflict (a, zz) do nothing", "1/1: no such column: zz"},
		{"insert into m values (1, 'n', null, 9) on conflict (a, b) do nothing", "19/1299: NOT NULL constraint failed: m.b"},
		{"insert into m values (5, 'n', 'x', 9), (null, 'n', 'x', 9) on conflict (a, b)" + update, "19/1299: NOT NULL constraint failed: m.a"},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) {
			d := keyTables(t)
			d.run(c.src).is(c.want)
			state := d.same()
			d.i.restart(true, engine.Options{})
			is.Equal(t, state, d.i.state(), "after a replay")
			if c.want == "" {
				d = keyTables(t)
				src := c.src + " returning a, b, v, w"
				is.Equal(t, d.o.runAsWritten(t, src).String(), d.i.queryValues(src, nil).String(), src)
				d.same()
			}
		})
	}

	t.Run("should refuse to set a column of the target, in any place of it", func(t *testing.T) {
		d := keyTables(t)
		for _, column := range []string{"a", "b"} {
			is.True(t, strings.Contains(d.run("insert into m values (1, 'n', 'x', 9) on conflict (b, a) do update set "+column+" = 2").got.message, "assignment to a column of the conflict target"))
		}
		d.same()
	})
}

func TestEngine_queryWithKeyOfSeveralColumns(t *testing.T) {
	d := keyTables(t)
	d.run("create index mv on m (v)").ok()
	d.run("create index lx on l (x, c)").ok()

	// access is how the query reads its table by the rules.
	for _, test := range []struct {
		src     string
		ordered bool
		access  string
	}{
		{"select * from m where b = 'x' and a = 2", true, "a get of one key"},
		{"select * from m where a = 2 and v is not null and 'x' = b", true, "a get of one key"},
		{"select * from m where a = 2 and b = 'zz'", true, "a get of one key"},
		{"select * from m where b = 'x'", false, "a scan with 1 pinned"},
		{"select * from m where a = 2", false, "a scan of every row"},
		{"select * from m where a > 1 and b = 'x'", false, "a scan with 1 pinned from a lower bound"},
		{"select * from m where a >= 1 and a < 3 and b = 'x' order by a desc", true, "a scan with 1 pinned between two bounds, in order"},
		{"select * from m where b > '' and a = 1", false, "a scan from a lower bound"},
		{"select * from m where b = null and a = 1", false, "no row"},
		{"select * from m where b = 'x' and a is null", false, "no row"},
		{"select * from m where v = 'q' and a = 2", false, "a scan of the index mv with 1 pinned"},
		{"select * from m where v = 'q' and b = 'x' and a = 2", false, "a get of one key"},
		{"select * from m where v = 'q' and b = 'x' and a > 1", false, "a scan of the index mv with 2 pinned from a lower bound"},
		{"select * from l where a = 1 and b = 1 and c = 2", true, "a get of one key"},
		{"select * from l where a = 1 and b = 1", false, "a scan with 2 pinned"},
		{"select * from l where a = 1 and c = 1", false, "a scan with 1 pinned"},
		{"select * from l where a = 1 and b >= 2 and b <= 3", false, "a scan with 1 pinned between two bounds"},
		{"select * from l where a = 1 and b > 1 and c = 1", false, "a scan with 1 pinned from a lower bound"},
		{"select * from l where b = 1 and c = 1", false, "a scan of every row"},
		{"select * from l where a = 1 and b in (3, 1)", false, "a scan with 1 pinned of 2 values"},
		{"select * from l where a in (1, 3) and b = 1", false, "a scan of 2 values and 1 pinned after them"},
		{"select * from l where a = 1 and b = 1 and c in (2, 1)", false, "a scan with 2 pinned of 2 values"},
		{"select * from l where a = 1 and (b = 1 or b = 3)", false, "a scan with 1 pinned"},

		{"select * from m order by b, a", true, "a scan of every row, in order"},
		{"select * from m order by b desc, a desc", true, "a scan of every row, in order"},
		{"select * from m order by b desc, a", true, "a scan of every row, sorted"},
		{"select * from m order by a, b", true, "a scan of every row, sorted"},
		{"select * from m where b = 'x' order by a desc", true, "a scan with 1 pinned, in order"},
		{"select * from m where b = 'x' order by b, a", true, "a scan with 1 pinned, in order"},
		{"select * from l where a = 1 order by b, c", true, "a scan with 1 pinned, in order"},
		{"select * from l where a = 1 order by b desc, c desc", true, "a scan with 1 pinned, in order"},
		{"select * from l where a = 1 order by b, c desc", true, "a scan with 1 pinned, sorted"},
		{"select * from l where b = 1 order by a, b, c", true, "a scan of every row, in order"},
		{"select v, a from m where v > 'p' order by v, b, a", true, "a scan of the index mv from a lower bound, in order"},
		{"select v, a from m order by v desc, b desc, a desc", true, ""},
		{"select * from l where x = 7 order by c, a, b", true, "a scan of the index lx with 1 pinned, in order"},

		{"select * from m order by b, a limit 2", true, "a scan of every row, in order"},
		{"select * from m order by a, b desc limit 3", true, "a scan of every row, sorted"},
		{"select * from m order by v, a, b limit 4", true, ""},
		{"select * from l where a = 1 and b = 1 order by c desc, a, b limit 1", true, "a scan with 2 pinned, in order"},
	} {
		d.draws(test.ordered, test.src)
		if test.access == "" {
			continue
		}
		table := "m"
		if strings.Contains(test.src, "from l") {
			table = "l"
		}
		a, ok := engine.PathAccessOf(test.src, d.table(table), d.indexes(table), nil, engine.Path{})
		is.True(t, ok, test.src)
		is.Equal(t, test.access, a.String(), test.src)
	}

	t.Run("should group, count, and take the distinct rows of a key of several columns", func(t *testing.T) {
		d := &duo{t: t, i: d.i, o: d.o}
		for _, src := range []string{
			"select b, count(*), max(a) from m group by b order by b",
			"select b, a, count(*) from m group by b, a order by b, a",
			"select a, b, count(v) from m group by a, b order by a desc, b",
			"select a, count(*) from m group by a order by a",
			"select a, count(*) from l where a = 1 group by a, b order by a, b",
			"select a, b, sum(x) from l group by a, b having count(*) > 1 order by a, b",
			"select a, b from l group by a, b order by b desc, a desc limit 2",
			"select distinct b, a from m order by b, a",
			"select distinct a, b, v from m order by a, b limit 3",
			"select distinct a from l order by a desc",
			"select distinct a, b from l where a = 1 order by a, b",
			"select distinct x from l order by x limit 2",
			"select count(distinct a), count(distinct b) from m",
			"select a, count(distinct b) from l group by a order by a",
			"select a, count(distinct x) from l where b = 1 group by a order by a",
			"select min(a), max(b), count(*) from m where b = 'x'",
		} {
			d.draws(true, src)
		}
	})

	t.Run("should read a key of several columns in a subquery", func(t *testing.T) {
		d := &duo{t: t, i: d.i, o: d.o}
		for _, src := range []string{
			"select * from s where n = (select a from m where b = 'x' and a = 2) order by k",
			"select k from s where m = (select b from m where b > 'x' order by b, a limit 1) order by k",
			"select k from s where exists (select 1 from m where b = 'x' and a = 3) and k > 4 order by k",
			"select a, b from m where b = (select max(b) from m) and a = (select min(a) from l where a = 1 and b = 3) order by b, a",
		} {
			d.draws(true, src)
		}
	})
}

// indexes are the declarations of the indexes of the table of the name in the log of the engine.
func (d *duo) indexes(table string) []*s4qlpb.CreateIndex {
	var all []*s4qlpb.CreateIndex
	for _, c := range readLog(d.i.store) {
		for _, ch := range c.changes {
			if ci := ch.GetCreateIndex(); ci != nil && ci.GetTable() == table {
				all = append(all, ci)
			}
		}
	}
	return all
}

func TestEngine_joinWithKeyOfSeveralColumns(t *testing.T) {
	d := keyTables(t)
	for _, src := range []string{
		// On every column of the key.
		"select s.k, m.a, m.b from s join m on m.b = s.m and m.a = s.k order by s.k, m.b, m.a",
		"select s.k, m.a, m.b from s join m on m.a = s.k and m.b = s.m order by s.k desc, m.b desc, m.a desc",
		"select s.k, m.a from s join m on m.a = s.k and m.b = 'x' order by s.k, m.b, m.a",
		"select s.k, m.a from s join m on m.a = 1 and m.b = s.m order by s.k, m.b, m.a",
		"select s.k, l.c from s join l on l.a = s.k and l.b = s.n and l.c = 1 order by s.k, l.a, l.b, l.c",
		"select x.a, x.b, y.v from m x join m y on y.a = x.a and y.b = x.b order by x.a, x.b, y.a, y.b",
		// On a leading part.
		"select s.k, m.a from s join m on m.b = s.m order by s.k, m.b, m.a",
		"select s.k, m.a from s join m on m.b = s.m and m.a > s.k order by s.k, m.b, m.a",
		"select s.k, m.a from s join m on m.b = s.m and m.a >= 2 and m.a <= 3 order by s.k, m.a, m.b",
		"select s.k, l.b, l.c from s join l on l.a = s.k order by s.k, l.a, l.b, l.c",
		"select s.k, l.b, l.c from s join l on l.a = s.k and l.b = s.n order by s.k, l.a desc, l.b, l.c",
		"select s.k, l.b, l.c from s join l on l.a = s.k and l.b >= s.n order by s.k, l.a, l.b, l.c limit 3",
		"select s.k, l.b, l.c from s join l on l.a = s.k and l.c = 1 order by s.k, l.a, l.b, l.c",
		"select s.k, m.v from m join s on s.k = m.a order by m.b, m.a, s.k",
		"select s.k, m.v from m join s on s.k = m.a where m.b = 'x' order by m.a, s.k, m.b",
		"select x.a, y.a from m x join m y on y.b = x.b order by x.b, x.a, y.b, y.a limit 5",
		// Every left row once where nothing matches.
		"select s.k, m.a, m.v from s left join m on m.b = s.m and m.a = s.k order by s.k, m.b, m.a",
		"select s.k, m.a, m.v from s left join m on m.b = s.m order by s.k, m.b, m.a",
		"select s.k, m.a, m.b from s left join m on m.b = s.m and m.a > s.k order by s.k, m.b, m.a",
		"select s.k from s left join m on m.b = s.m and m.a = s.k where m.a is null order by s.k",
		"select s.k, l.c from s left join l on l.a = s.k and l.b = s.n where s.k > 1 order by s.k, l.a, l.b, l.c",
		"select s.m, count(m.a) from s left join m on m.b = s.m group by s.m order by s.m",
		"select distinct m.b from s join m on m.b = s.m order by m.b",
		// Three tables, each looked up by columns of the tables before it.
		"select s.k, m.a, l.b, l.c from s join m on m.b = s.m join l on l.a = m.a and l.b = s.n order by s.k, m.b, m.a, l.a, l.b, l.c",
		"select s.k, m.a, l.b, l.c from s left join m on m.b = s.m and m.a > s.k left join l on l.a = m.a order by s.k, m.b desc, m.a desc, l.a, l.b, l.c",
		"select s.k, m.a, l.c from s join m on m.b = s.m join l on l.a = s.k and l.b = m.a and l.c = 1 order by s.k, m.b, m.a, l.b, l.a, l.c limit 3",
		"select x.b, x.a, s.k, y.a from m x join s on s.k = x.a left join m y on y.b = x.b and y.a = s.k order by x.b, x.a, s.k, y.b, y.a",
		"select m.b, m.a, count(l.c) from s join m on m.b = s.m left join l on l.a = m.a and l.b >= s.n group by m.b, m.a order by m.b, m.a",
	} {
		d.draws(true, src)
	}
	for _, src := range []string{
		"select s.k, m.a, m.b from s join m on m.b = s.m and m.a = s.k",
		"select s.k, m.a from s join m on m.b = s.m",
		"select s.k, l.b, l.c from s left join l on l.a = s.k",
		"select s.k, m.a, l.b, l.c from s join m on m.b = s.m left join l on l.a = m.a",
		"select s.k, m.a, l.b, l.c from s left join m on m.b = s.m and m.a = s.k join l on l.a = s.k and l.b > m.a",
	} {
		d.draws(false, src)
	}

	t.Run("should refuse a join on another column of the key than the first, and run it with the index that the message names", func(t *testing.T) {
		d := &duo{t: t, i: d.i, o: d.o}
		const join = "select s.k, m.b from s join m on m.a = s.k order by s.k, m.b, m.a"
		d.refused("join without a lookup on m; create an index on m(a) or write the tables in the other order", "m on", join,
			"select s.k, m.b from m join s on m.a = s.k order by s.k, m.b, m.a", "create index ma on m(a)")
		is.EqualSlice(t, d.o.runAsWritten(t, join).rows, d.i.query("select s.k, m.b from m join s on m.a = s.k order by s.k, m.b, m.a").rows)
		d.draws(true, join)
	})

	t.Run("should refuse a LIMIT under an order without every column of both keys, and run it with the columns that the message names", func(t *testing.T) {
		d := &duo{t: t, i: d.i, o: d.o}
		const join = "select s.k, m.a from s join m on m.b = s.m order by "
		d.refused("LIMIT on a join without ORDER BY on both primary keys; include s.k, m.b, m.a", "2", join+"s.k, m.b limit 2", join+"s.k, m.b, m.a limit 2")
		d.draws(true, join+"s.k, m.b, m.a limit 2")
		const three = "select s.k, m.a, l.c from s join m on m.b = s.m join l on l.a = s.k order by "
		d.refused("LIMIT on a join without ORDER BY on all primary keys; include s.k, m.b, m.a, l.a, l.b, l.c", "2", three+"s.k, m.b, m.a, l.a, l.b limit 2", three+"s.k, m.b, m.a, l.a, l.b, l.c limit 2")
	})

	t.Run("should move a condition on a later table as the message says, where a leading part of its key finds its rows", func(t *testing.T) {
		d := &duo{t: t, i: d.i, o: d.o}
		const early = "select s.k, m.a, l.b, l.c from s join m on m.b = s.m and l.c >= m.a join l on l.a = s.k order by s.k, m.b, m.a, l.a, l.b, l.c"
		const moved = "select s.k, m.a, l.b, l.c from s join m on m.b = s.m join l on l.a = s.k where l.c >= m.a order by s.k, m.b, m.a, l.a, l.b, l.c"
		d.refused("ON that names l, a table after its join; move the condition into WHERE for the same rows", "m on", early, moved)
		is.EqualSlice(t, d.o.runAsWritten(t, early).rows, d.i.query(moved).rows)
	})
}

func TestEngine_conflictOfKeyOfSeveralColumns(t *testing.T) {
	t.Run("should give by the rewrite of ON CONFLICT in a PRIMARY KEY the rows that SQLite gives by the clause", func(t *testing.T) {
		for _, c := range []struct{ action, columns, second, conflict string }{
			{"abort", ", v int default 7, w int", "(a, b, w) values (1, 1, 5)", ""},
			{"fail", ", v int default 7, w int", "(a, b, w) values (1, 1, 5)", ""},
			{"rollback", ", v int default 7, w int", "(a, b, w) values (1, 1, 5)", ""},
			{"ignore", ", v int default 7, w int", "(a, b, w) values (1, 1, 5), (2, 1, 6)", " on conflict (b, a) do nothing"},
			// The column that the insert leaves out gets its default.
			{"replace", ", v int default 7, w int", "(a, b, w) values (1, 1, 5), (2, 1, 6)", " on conflict (b, a) do update set v = excluded.v, w = excluded.w"},
			{"replace", "", "values (1, 1), (2, 1)", " on conflict (b, a) do nothing"},
		} {
			i, o := newInstance(t, engine.Options{}), newOracle(t)
			create := "create table t (a int, b int" + c.columns + ", primary key (b, a)%v) strict, without rowid"
			first := "insert into t (a, b) values (1, 1), (1, 2)"
			is.Equal(t, "", o.run(t, fmt.Sprintf(create, " on conflict "+c.action)).err)
			is.Equal(t, "", i.exec(fmt.Sprintf(create, "")).err)
			is.Equal(t, "", o.run(t, first).err)
			is.Equal(t, "", i.exec(first).err)
			is.Equal(t, o.run(t, "insert into t "+c.second).err, i.exec("insert into t "+c.second+c.conflict).err, c.action)
			is.EqualSlice(t, o.run(t, "select * from t order by b, a").rows, i.query("select * from t order by b, a").rows, c.action)
		}
	})
}

func TestEngine_refusedRowValueWithKeyOfSeveralColumns(t *testing.T) {
	t.Run("should refuse a row value, and give SQLite's rows for it by the conditions that the message names", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (a int, b int, v int, primary key (a, b)) strict, without rowid",
			"insert into t values (0, 3, 0), (1, 1, 1), (1, 2, 2), (1, 3, 3), (2, 1, 4), (2, 2, 5), (3, 0, 6)")
		const refusal = "row value; compare each column, as in a = 1 AND b = 2, a >= 1 AND (a > 1 OR b > 2) for (a, b) > (1, 2), ((a = 1 AND b = 2) OR (a = 3 AND b = 4)) for IN, or ((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 4)) for NOT IN"
		for _, c := range []struct{ where, rewrite string }{
			{"(a, b) = (1, 2)", "a = 1 AND b = 2"},
			{"(a, b) > (1, 2)", "a >= 1 AND (a > 1 OR b > 2)"},
			{"(a, b) in ((1, 2), (3, 4))", "((a = 1 AND b = 2) OR (a = 3 AND b = 4))"},
			{"(a, b) in (values (1, 2), (3, 0))", "((a = 1 AND b = 2) OR (a = 3 AND b = 0))"},
			{"(a, b) not in ((1, 2), (3, 0))", "((a <> 1 OR b <> 2) AND (a <> 3 OR b <> 0))"},
			// Beside another condition.
			{"v < 6 and (a, b) = (1, 2)", "v < 6 and a = 1 AND b = 2"},
			{"v < 6 and (a, b) > (1, 2)", "v < 6 and a >= 1 AND (a > 1 OR b > 2)"},
			{"v < 6 and (a, b) in ((1, 2), (3, 0))", "v < 6 and ((a = 1 AND b = 2) OR (a = 3 AND b = 0))"},
		} {
			src := "select * from t where " + c.where + " order by a, b"
			rewrite := "select * from t where " + c.rewrite + " order by a, b"
			d.refused(refusal, c.where[strings.Index(c.where, "(a, b)"):], src)
			d.draws(true, rewrite)
			is.EqualSlice(t, d.o.runAsWritten(t, src).rows, d.i.query(rewrite).rows, rewrite)
		}
	})
}

func TestEngine_telemetryWithKeyOfSeveralColumns(t *testing.T) {
	t.Run("should say that a part of the key reads by the primary key, and how many rows it reads", func(t *testing.T) {
		h := &events{}
		d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
		for _, src := range []string{
			"create table t (a int, b int, v int, primary key (a, b)) strict, without rowid",
			"insert into t values (1, 1, 1), (1, 2, 2), (1, 3, 3), (2, 1, 4), (2, 2, 5), (3, 1, 6)",
		} {
			d.run(src).ok()
		}
		for _, c := range []struct{ where, access, read string }{
			{"a = 1 and b = 2", "primary_key", "1"},
			{"a = 1", "primary_key", "3"},
			{"a = 1 and b > 1", "primary_key", "2"},
			{"b = 1", "full_scan", "6"},
		} {
			d.run("select v from t where " + c.where).ok()
			ev, _ := h.last(t)
			is.Equal(t, c.access, ev["statement.access"], c.where)
			is.Equal(t, c.read, ev["statement.rows_read"], c.where)
		}
	})
}

func TestEngine_limitWithKeyOfSeveralColumns(t *testing.T) {
	t.Run("should refuse a LIMIT that a column of the key does not order, and run it with the columns that the message names", func(t *testing.T) {
		d := newDuo(t, 0, `create table t ("order" int, a int, v int, primary key (a, "order")) strict, without rowid`, "insert into t values (1, 1, 1), (2, 1, 1), (1, 2, 1)")
		const without = "LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key a, \"order\""
		const ties = "LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key a, \"order\""
		d.refused(without, "2", "select * from t limit 2", `select * from t order by a, "order" limit 2`)
		const lacks = "LIMIT under an ORDER BY that can tie; add %v to the ORDER BY, so that it holds the primary key a, \"order\" of t"
		d.refused(ties, "2", "select * from t order by v limit 2", `select * from t order by v, a, "order" limit 2`)
		d.refused(fmt.Sprintf(lacks, `"order"`), "2", "select * from t order by a limit 2", `select * from t order by a, "order" limit 2`)
		d.refused(fmt.Sprintf(lacks, "a"), "2", `select * from t order by v, "order" limit 2`, `select * from t order by v, "order", a limit 2`)
		// A condition that pins a column does not take its place in the ORDER BY.
		d.refused(fmt.Sprintf(lacks, "a"), "2", `select * from t where a = 1 order by "order" limit 2`, `select * from t where a = 1 order by "order", a limit 2`)
		access, ok := engine.PathAccessOf(`select * from t where a = 1 order by "order", a limit 2`, d.table("t"), nil, nil, engine.Path{})
		is.True(t, ok && access.Delivered, "the column that the condition pins costs no sort")
		// The name of the table before a column makes no join.
		d.refused(strings.Replace(without, `key a, "order"`, `key t.a, t."order"`, 1), "2", "select t.v, v from t limit 2", `select t.v, v from t order by t.a, t."order" limit 2`)
		d.refused(`LIMIT under an ORDER BY that can tie; add t."order" to the ORDER BY, so that it holds the primary key t.a, t."order" of t`, "2",
			"select t.v from t order by t.a limit 2", `select t.v from t order by t.a, t."order" limit 2`)
		// An alias of the select list hides a column of its name from ORDER BY, unless it is of that column.
		d.refused(`LIMIT under an ORDER BY that can tie; add t.a to the ORDER BY, so that it holds the primary key t.a, "order" of t`, "2",
			`select v as A, "order" from t order by "order" limit 2`, `select v as A, "order" from t order by "order", t.a limit 2`)
		d.refused(strings.Replace(without, "key a", "key z.a", 1), "2", "select -v as a from t as z limit 2", `select -v as a from t as z order by z.a, "order" limit 2`)
		d.refused(strings.Replace(without, `a, "order"`, `a, t."order"`, 1), "2", `select a as a, 1 as "order" from t limit 2`, `select a as a, 1 as "order" from t order by a, t."order" limit 2`)
		// After a star, ORDER BY takes no bare name that is an alias, also of the column.
		d.refused(strings.Replace(without, "key a", "key t.a", 1), "2", "select *, a as a from t limit 2", `select *, a as a from t order by t.a, "order" limit 2`)
	})
}

func TestEngine_bodyWithKeyOfSeveralColumns(t *testing.T) {
	t.Run("should give SQLite's rows and order over a body, by aliases and positions", func(t *testing.T) {
		d := keyTables(t)
		for _, src := range []string{
			"with c as (select b, a, w from m) select a as x, w from c order by b, x limit 3",
			"with c as (select b, a, w from m) select * from c order by 1 desc, 2 limit 4",
			"with c as (select b, a, w from m) select *, a + 1 as b from c order by 4, 1, 2",
			"with c as (select a, b, c as z from l where x > 2) select z, b, a from c order by 3, 2, 1 desc limit 3",
			"with c as (select b, count(*) as n from l group by b) select n as x, b from c order by x desc, 2",
			"with c as (select a as p, b as q, max(x) as x from l group by 1, q) select q + 1 as p, sum(x) as s from c group by 1 order by s desc, 1",
			"with c as (select a as p, b as q, max(x) as x from l group by 1, q) select p, count(*) from c group by p order by 2 desc, p limit 2",
			"select x + 1 as y, count(*) from (select b, a, x from l where b < 3) as c group by y order by 2 desc, y",
			"with c as (select b, a, w from m order by b, a limit 4) select b as g, min(a) from c group by g order by 1",
		} {
			d.draws(true, src)
		}
	})
}

func TestEngine_inSubqueryWithKeyOfSeveralColumns(t *testing.T) {
	const own = "with c(p, q) as (select b as g, count(*) from l group by g) "

	t.Run("should give SQLite's rows for the values of a subquery, in a body and around one", func(t *testing.T) {
		d := keyTables(t)
		for _, src := range []string{
			"select b, a from m where a in (select a from l) order by b, a",
			"select b, a from m where a not in (select b from l where x > 4) order by 1, 2 limit 2",
			"select a, b, c from l where b in (select a from m group by a having count(*) > 1) order by 1, 2, 3",
			"select a, b, c from l where a in (select max(b) from l group by a, c) order by a, b, c",
			"select a as y, count(*) from l where b in (select n as q from s group by q order by count(*) desc, 1 limit 1) group by y order by 2 desc, y",
			"with c as (select b, a, w from m where a in (select k from s where k < 3)) select a as x, w from c where w in (select a from l) order by b, x limit 3",
			own + "select q as x from c where p in (select a from m) order by x",
			own + "select p, q from c where p + 1 not in (select n from s where n is not null) order by 2, 1",
			own + "select q, count(*) from c group by 1 having count(*) in (select k from s) order by 1",
			"select m.b, m.a, l.c from m join l on l.a = m.a and l.b in (select k from s) order by 1, 2, l.a, l.b, 3",
		} {
			d.draws(true, src)
		}
	})

	t.Run("should change the rows that SQLite changes, and give their returned rows", func(t *testing.T) {
		d := keyTables(t)
		for _, src := range []string{
			"update m set a = a + 10 where a in (select k from s where k < 3) returning b, a",
			"update l set c = c + 10 where b in (select b from l group by b having count(*) > 1) returning *",
			"delete from m where b not in (select m from s where m is not null) or a in (select a from m where w = 5) returning a, b",
			"delete from l where a in (select b from l) returning a, b, c",
		} {
			d.run(src).ok()
			d.same()
		}
	})

	t.Run("should change the rows that a correlated subquery finds", func(t *testing.T) {
		for _, src := range []string{
			"delete from m where a in (select k from s where s.n = m.w)",
			"update m set w = 0 where w not in (select n from s where s.k = m.a)",
			"delete from m where a in (select max(k) from s where s.n = m.w)",
			"delete from m where not exists (select 1 from s where s.k = m.a and s.n = m.w) returning b, a",
			"update m set w = (select max(s.n) from s where s.k = m.a) where b = 'x'",
		} {
			d := keyTables(t)
			d.run(src).ok()
			d.same()
		}
	})
}

func TestEngine_inSubqueryOverBody(t *testing.T) {
	t.Run("should refuse a CTE or a subquery in FROM in the subquery of IN, and give SQLite's rows with its values in the list", func(t *testing.T) {
		const (
			with = "with z as (select a as g, count(*) as n from l group by g) "
			read = "select g from z where n > 1"
			from = "select g from (select a as g, count(*) as n from l group by g) as z where n > 1"
		)
		d := keyTables(t)
		is.EqualSlice(t, []string{"1", "2"}, d.i.query(with+read+" order by 1").rows)
		is.EqualSlice(t, []string{"1", "2"}, d.i.query(from+" order by 1").rows)
		for _, c := range []struct{ what, at, src, rewrite string }{
			{"CTE in a subquery; run the subquery in a statement of its own, with its CTE before it, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "z where",
				with + "select b, a from m where a in (" + read + ") order by 1, 2", "select b, a from m where a in (1, 2) order by 1, 2"},
			{"subquery in FROM of a subquery; run the outer subquery in a statement of its own, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "(select a as g",
				"select b, a from m where a not in (" + from + ") order by 1, 2", "select b, a from m where a not in (1, 2) order by 1, 2"},
		} {
			d.refused(c.what, c.at, c.src)
			d.draws(true, c.rewrite)
			is.EqualSlice(t, d.o.runAsWritten(t, c.src).rows, d.i.query(c.rewrite).rows, c.src)
		}
	})

	t.Run("should refuse a term of GROUP BY and ORDER BY in the subquery of IN with what to write", func(t *testing.T) {
		d := keyTables(t)
		d.refused("value in GROUP BY; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "z)", "select k from s where k in (select 1 as z from l group by z)", "select k from s where k in (1)")
		d.refused("expression in ORDER BY; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "x + 1", "select k from s where k in (select a from l order by x + 1, a, b, c limit 2)", "select k from s where k in (3, 2)")
	})
}
