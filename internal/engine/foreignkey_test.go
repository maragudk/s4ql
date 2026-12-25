package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

const keyFailed = "19/787: FOREIGN KEY constraint failed"

// foreignTables holds the tables of the tests of foreign keys. The table p has the key id, the unique (x, y), and
// the unique index pu on u. Its children are n, whose key has no action, c, whose key cascades and whose row
// g references in turn, and s, whose key of two columns is set to NULL. The table t references itself, with a
// cascade by up and a null by next.
var foreignTables = []string{
	"create table p (id int primary key, x int, y text, u int, unique (x, y)) strict, without rowid",
	"create unique index pu on p (u)",
	"create table n (k int primary key, a int references p (id)) strict, without rowid",
	"create table c (k int primary key, a int not null references P (ID) on delete cascade, v int) strict, without rowid",
	"create table g (k int, l int, v int, primary key (l, k), foreign key (k) references c (k) on delete cascade) strict, without rowid",
	"create table s (k int primary key, y text, x int, v int, foreign key (y, x) references p (y, x) on delete set null) strict, without rowid",
	"create table t (k int primary key, up int references t (k) on delete cascade, next int references t (k) on delete set null, v int) strict, without rowid",
	"insert into p values (1, 10, 'a', 100), (2, 20, 'b', 200), (3, 30, 'c', 300), (4, null, 'd', null), (5, 50, null, 500)",
	"insert into n values (1, 3), (2, null)",
	"insert into c values (1, 1, 1), (2, 1, 2), (3, 2, 3)",
	"insert into g values (1, 1, 1), (2, 1, 2), (2, 2, 3), (3, 1, 4)",
	"insert into s values (1, 'a', 10, 1), (2, 'a', 10, 2), (3, 'b', null, 3), (4, null, 10, 4), (5, 'c', 30, 5)",
	"insert into t values (1, null, 2, 1), (2, 1, 3, 2), (3, 2, 1, 3), (4, null, 3, 4), (5, 4, 5, 5), (6, 6, 6, 6)",
}

// foreignStep runs src on [foreignTables], on the engine and on SQLite, alone and with RETURNING, requires that both
// give want, and that a replay gives the rows that both hold.
func foreignStep(t *testing.T, src, want string) {
	t.Helper()
	d := newDuo(t, 0, foreignTables...)
	d.run(src).is(want)
	state := d.same()
	is.True(t, strings.Contains(state, "s (y, x) references p (y, x) SET NULL\n"), state)
	d.i.restart(true, engine.Options{})
	is.Equal(t, state, d.i.state(), "after a replay")

	d = newDuo(t, 0, foreignTables...)
	returning := src + " returning *"
	is.Equal(t, d.o.runAsWritten(t, returning).String(), d.i.queryValues(returning, nil).String(), returning)
	d.same()
}

func TestEngine_foreignKeyWrites(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		// The child: a parent that is there, that is not, NULL, and keys of several columns.
		{"insert into n values (9, 1)", ""},
		{"insert into n values (9, 9)", keyFailed},
		{"insert into n values (9, null)", ""},
		{"insert into n (k) values (9)", ""},
		{"insert into n values (9, 9), (9, 1)", "19/1555: UNIQUE constraint failed: n.k"},
		{"insert into n values (9, 1), (10, 9), (11, 2)", keyFailed},
		{"insert into s values (9, 'a', 10, 0)", ""},
		{"insert into s values (9, 'a', 20, 0)", keyFailed},
		{"insert into s values (9, 'z', 10, 0)", keyFailed},
		{"insert into s values (9, 'z', null, 0)", ""},
		{"insert into s values (9, null, 77, 0)", ""},
		{"insert into s values (9, 'd', 1, 0)", keyFailed},
		{"update n set a = 9 where k = 1", keyFailed},
		{"update n set a = 2", ""},
		{"update n set a = null", ""},
		{"update n set a = k + 8", keyFailed},
		{"update n set k = k + 100", ""},
		{"update s set x = 20", keyFailed},
		{"update s set y = 'b', x = 20", ""},
		{"update s set v = 9", ""},
		{"update g set k = 3, l = v + 10", ""},
		{"update g set k = 9 where v = 1", keyFailed},
		// A row that references itself, or a row of the same statement, also one that comes later.
		{"insert into t values (9, 9, 9, 0)", ""},
		{"insert into t values (9, 10, null, 0), (10, null, 9, 0)", ""},
		{"insert into t values (9, 10, null, 0), (11, null, 9, 0)", keyFailed},
		{"update t set k = k + 1", "19/1555: UNIQUE constraint failed: t.k"},
		{"update t set k = 10, up = 10, next = 10 where k = 6", ""},
		{"update t set k = 10 where k = 6", keyFailed},
		{"update t set k = k + 10, up = up + 10, next = next + 10", ""},
		{"update t set k = k + 10, up = up + 10", keyFailed},
		// The parent: its key, its unique columns, and columns that no key references.
		{"update p set id = 9 where id = 5", ""},
		{"update p set id = 9 where id = 3", keyFailed},
		{"update p set id = 9 where id = 1", keyFailed},
		{"update p set id = id where id = 1", ""},
		{"update p set id = id + 10", keyFailed},
		{"update p set x = 11 where id = 1", keyFailed},
		{"update p set x = null where id = 1", keyFailed},
		{"update p set x = 21 where id = 2", ""},
		{"update p set u = u + 1", ""},
		{"update p set x = 10, y = 'a', u = 0 where id = 1", ""},
		{"delete from n where k = 1", ""},
		// Actions, and a row that keeps the parent.
		{"delete from p where id = 1", ""},
		{"delete from p where id = 2", ""},
		{"delete from p where id = 3", keyFailed},
		{"delete from p where id = 4", ""},
		{"delete from p where id in (1, 2, 4)", ""},
		{"delete from p", keyFailed},
		{"delete from c", ""},
		{"delete from c where v = 2", ""},
		{"delete from t where k = 1", ""},
		{"delete from t where k = 2", ""},
		{"delete from t where k = 3", ""},
		{"delete from t where k in (1, 2, 3)", ""},
		{"delete from t where k in (2, 4)", ""},
		{"delete from t where k = 6", ""},
		{"delete from t", ""},
		// Upserts in both branches.
		{"insert into n values (1, 9) on conflict (k) do nothing", ""},
		{"insert into n values (9, 9) on conflict (k) do nothing", keyFailed},
		{"insert into n values (1, 9) on conflict (k) do update set a = excluded.a", keyFailed},
		{"insert into n values (1, 2) on conflict (k) do update set a = excluded.a", ""},
		{"insert into n values (1, 9), (3, 2) on conflict (k) do update set a = 1", ""},
		{"insert into p values (1, 1, 'z', 1) on conflict (id) do update set x = 11", keyFailed},
		{"insert into p values (9, 1, 'z', 200) on conflict (u) do update set x = excluded.x", ""},
		{"insert into p values (9, 10, 'a', 1) on conflict (x, y) do update set id = excluded.id", keyFailed},
		{"insert into p values (9, 50, 'z', 500) on conflict (u) do update set id = excluded.id", ""},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) { foreignStep(t, c.src, c.want) })
	}

	t.Run("should take a statement back that fails and go on, in a transaction and in one that rolls back", func(t *testing.T) {
		d := newDuo(t, 0, foreignTables...)
		before := d.same()
		for _, commit := range []bool{false, true} {
			d.begin()
			d.run("delete from p where id = 1").ok()
			d.run("insert into c values (9, 1, 0)").is(keyFailed)
			d.run("delete from p").is(keyFailed)
			d.run("insert into c values (9, 3, 0)").ok()
			d.run("insert into g values (9, 1, 0)").ok()
			d.run("update c set k = 10 where k = 9").is(keyFailed)
			d.run("delete from n where k = 1").ok()
			d.run("delete from p where id = 3").ok()
			d.run("select count(*) from c").ok()
			d.end(commit)
			if !commit {
				is.Equal(t, before, d.same())
			}
		}
		after := d.same()
		is.True(t, before != after)
		d.i.restart(true, engine.Options{})
		is.Equal(t, after, d.i.state())
	})

	t.Run("should give the error of the first row that fails in SQLite's order of an update of a foreign key, which is that of the key", func(t *testing.T) {
		for _, setup := range [][]string{
			{"create table p (a int primary key) strict, without rowid", "create table c (k int primary key, i int, v int references p (a), w int not null) strict, without rowid"},
			{"create table c (k int primary key, i int, v int, w int not null, unique (v)) strict, without rowid", "create table d (k int primary key, r int references c (v)) strict, without rowid"},
		} {
			d := newDuo(t, 0, setup...)
			d.run("create index ci on c (i)").ok()
			d.run("insert into c values (1, 9, null, 1), (2, 8, null, 2)").ok()
			d.run("update c set v = null, w = case k when 1 then null else abs(-9223372036854775807 - 1) end where i > 0").is("19/1299: NOT NULL constraint failed: c.w")
		}
	})

	t.Run("should cascade over 1,000 rows and give SQLite's error for more, and change nothing then", func(t *testing.T) {
		for _, n := range []int{1000, 1001} {
			d := newDuo(t, 0, "create table t (k int primary key, up int references t (k) on delete cascade) strict, without rowid")
			var rows []string
			for i := range n {
				up := fmt.Sprint(i - 1)
				if i == 0 {
					up = "null"
				}
				rows = append(rows, fmt.Sprintf("(%v, %v)", i, up))
			}
			d.run("insert into t values " + strings.Join(rows, ", ")).ok()
			want := ""
			if n > 1000 {
				want = "1/1: triggers nested too deep"
			}
			d.run("delete from t where k = 0").is(want)
			d.same()
			// The advice: the rows at the end of the chain first.
			d.run("delete from t where k >= 500").ok()
			d.run("delete from t where k = 0").ok()
			is.True(t, strings.Contains(d.same(), "): \n"))
		}
	})

	t.Run("should cascade around a cycle of two tables and of three rows, and set to NULL around one", func(t *testing.T) {
		for _, action := range []string{"cascade", "set null", "no action"} {
			d := newDuo(t, 0, "create table a (k int primary key) strict, without rowid",
				"create table b (k int primary key, a int references a (k) on delete "+action+") strict, without rowid",
				"alter table a add column b int references b (k) on delete "+action,
				"insert into a values (1, null), (2, null), (3, null)", "insert into b values (1, 2), (2, 3), (3, 1)", "update a set b = k")
			want := ""
			if action == "no action" {
				want = keyFailed
			}
			d.run("delete from a where k = 1").is(want)
			state := d.same()
			d.i.restart(true, engine.Options{})
			is.Equal(t, state, d.i.state())
			d.run("delete from a").is(want)
			d.run("drop table a").is("not supported")
			d.run("drop table b").is("not supported")
		}
	})

	t.Run("should name the keys that the statement can break beside SQLite's message", func(t *testing.T) {
		for _, c := range []struct{ src, advice string }{
			{"insert into n values (9, 9)", "a row with the values must be in the table that is referenced when the statement ends: n (a) REFERENCES p (id)"},
			{"insert into s values (9, 'a', 20, 0)", "a row with the values must be in the table that is referenced when the statement ends: s (y, x) REFERENCES p (y, x)"},
			{"delete from p", "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: n (a) REFERENCES p (id)"},
			{"update p set id = 9 where id = 1", "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: c (a) REFERENCES p (id), n (a) REFERENCES p (id), s (y, x) REFERENCES p (y, x)"},
			{"update g set k = 9 where v = 1", "a row with the values must be in the table that is referenced when the statement ends: g (k) REFERENCES c (k)"},
			{"update t set k = 10 where k = 6", "a row with the values must be in the table that is referenced when the statement ends: t (up) REFERENCES t (k), t (next) REFERENCES t (k); and before the values of a row go, " +
				"delete the rows that reference them, or set their columns to NULL or to those of another row: t (up) REFERENCES t (k), t (next) REFERENCES t (k)"},
		} {
			i := newInstance(t, engine.Options{})
			for _, s := range foreignTables {
				is.Equal(t, "", i.exec(s).err, s)
			}
			_, err := i.c.Exec(t.Context(), c.src)
			e, ok := errors.AsType[*sqlerr.Error](err)
			is.True(t, ok, c.src)
			is.Equal(t, "FOREIGN KEY constraint failed", e.Message)
			is.Equal(t, c.advice, e.Advice)
		}
	})
}

func TestEngine_foreignKeyTables(t *testing.T) {
	const tail = " strict, without rowid"
	setup := []string{
		"create table p (id int primary key, x int, y text, u int, w int, r real, unique (x, y))" + tail,
		"create unique index pu on p (u)",
		"create index pw on p (w)",
		"create table q (a int, b int, z int references p (id) on delete set null, primary key (a, b), unique (z))" + tail,
	}

	t.Run("should create the keys that SQLite reads, and have them after a replay and a restart on the same cache", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		d.run("create table c (k INTEGER primary key references p (id), x int, y text, foreign key (y, x) references P (Y, x) on delete set null, a int, b int)" + tail).is("1/1: near \"a\": syntax error")
		d.run("create table c (k INTEGER primary key references p (id), x int, y text, a int, b int unique references c (b), foreign key (y, x) references P (Y, x) on delete set null, foreign key (b, a) references q (b, a) on delete cascade)" + tail).ok()
		d.run("alter table c add column d int references p (u) on delete cascade references c (k) on delete no action").ok()
		d.run("insert into p values (1, 1, 'a', 1, 1, 1.0)").ok()
		d.run("insert into q values (1, 2, 1)").ok()
		d.run("insert into c values (1, 1, 'a', 2, 1, 1)").is(keyFailed)
		d.run("insert into c values (1, 1, 'a', 1, 2, 1)").ok()
		state := d.same()
		is.Equal(t, 7, strings.Count(state, " references "), state)
		for _, empty := range []bool{true, false} {
			d.i.restart(empty, engine.Options{})
			is.Equal(t, state, d.i.state())
			d.run("insert into c values (3, 1, 'a', 3, 3, 1)").is(keyFailed)
		}
	})

	for _, c := range []struct{ src, want string }{
		{"create table c (k int primary key, a int references zz (id), a int)" + tail, "1/1: duplicate column name: a"},
		{"create table c (k int primary key default (k) references p (id, x))" + tail, "1/1: default value of column [k] is not constant"},
		{"create table c (k int primary key references p (id, x) default (k))" + tail, "1/1: foreign key on k should reference only one column of table p"},
		{"create table c (k int primary key, foreign key (k) references zz (a, b))" + tail, "1/1: number of columns in foreign key does not match the number of columns in the referenced table"},
		{"create table c (k int primary key, foreign key (kk) references zz (a))" + tail, `1/1: unknown column "kk" in foreign key definition`},
		{"create table p (k int primary key, a int references zz (id))" + tail, "1/1: table p already exists"},
		{"create table if not exists p (k int primary key, a int references zz (id))" + tail, ""},
		{"alter table p add column id int references zz (id)", "1/1: duplicate column name: id"},
		{"alter table zz add column a int references zz (id)", "1/1: no such table: zz"},
		{"alter table p add column a int default (x) references p (id, x)", "1/1: default value of column [a] is not constant"},
		{"alter table p add column a int references p (id, x) default (x)", "1/1: foreign key on a should reference only one column of table p"},
		{"alter table p add column a int references p (id) default 1", ""},
		{"drop table q", ""},
		{"drop index pw", ""},
		{"drop index pu", ""},
	} {
		t.Run("should give SQLite's answer to "+c.src, func(t *testing.T) { pin(t, setup, c.src, c.want) })
	}

	t.Run("should give SQLite's errors of an added column with a key on a table with rows", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		d.run("insert into p values (1, 1, 'a', 1, 1, 1.0)").ok()
		d.run("alter table p add column a int default 1 references p (id)").is("1/1: Cannot add a REFERENCES column with non-NULL default value")
		d.run("alter table p add column a int not null references p (id)").is("1/1: Cannot add a NOT NULL column with default value NULL")
		d.run("alter table p add column a int default null references p (id)").ok()
		d.run("update p set a = 2").is(keyFailed)
		d.run("update p set a = 1").ok()
		d.same()
	})

	// The refusals of a key that SQLite takes, and then fails on or never enforces.
	for _, c := range []struct{ src, message, at string }{
		{"create table c (k int primary key, a int references zz (id))" + tail, "FOREIGN KEY to the table zz, which does not exist; create it first, and where the two reference each other, create both without this key and then add its column with ALTER TABLE ADD COLUMN", "zz"},
		{"alter table p add column a int references zz (id)", "FOREIGN KEY to the table zz, which does not exist; create it first, and where the two reference each other, create both without this key and then add its column with ALTER TABLE ADD COLUMN", "zz"},
		{"create table c (k int primary key, a int references pw (id))" + tail, "FOREIGN KEY to the table pw, which does not exist; create it first, and where the two reference each other, create both without this key and then add its column with ALTER TABLE ADD COLUMN", "pw"},
		{"create table c (k int primary key, a int references p (zz))" + tail, "FOREIGN KEY to the column zz, which the table p does not have; name columns of its PRIMARY KEY or of a UNIQUE", "zz"},
		{"create table c (k int primary key, a int references p (w))" + tail, "FOREIGN KEY to columns of the table p that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "p (w)"},
		{"create table c (k int primary key, a int references p (x))" + tail, "FOREIGN KEY to columns of the table p that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "p (x)"},
		{"create table c (k int primary key, a int, foreign key (k, a) references p (id, u))" + tail, "FOREIGN KEY to columns of the table p that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "p (id"},
		{"create table c (k int primary key, a int references c (a))" + tail, "FOREIGN KEY to columns of the table c that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "c (a)"},
		{"create table c (k int primary key, a text references p (id))" + tail, "FOREIGN KEY from the column a of the type TEXT to id of the type INT; give the two the same type", "id)"},
		{"create table c (k int primary key, a int references p (r))" + tail, "FOREIGN KEY from the column a of the type INT to r of the type REAL; give the two the same type", "r))"},
		{"create table c (k int primary key, a int references q (z))" + tail, "FOREIGN KEY to the column z, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before the DELETE, in the same transaction, set the column to NULL with an UPDATE", "q (z)"},
		{"create table c (k int primary key, a int unique references p (id) on delete set null, b int references c (a))" + tail, "FOREIGN KEY to the column a, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before the DELETE, in the same transaction, set the column to NULL with an UPDATE", "c (a)"},
		{"drop table p", "DROP TABLE of a table that a FOREIGN KEY references; drop q first, or to keep its rows, in one transaction read them, drop it, and after the DROP TABLE create it again and insert them", "p"},
	} {
		t.Run("should refuse "+c.src, func(t *testing.T) {
			i := newInstance(t, engine.Options{})
			for _, s := range setup {
				is.Equal(t, "", i.exec(s).err, s)
			}
			state := i.state()
			_, err := i.c.Exec(t.Context(), c.src)
			e, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint(err))
			is.Equal(t, c.message, e.What)
			is.Equal(t, strings.LastIndex(c.src, c.at), e.Offset)
			is.Equal(t, state, i.state())
			// In a read-only transaction, a refusal that needs no look at the keys of other tables comes too.
			is.NotError(t, i.c.BeginReadOnly(t.Context()))
			is.True(t, i.exec(c.src).err != "")
			is.NotError(t, i.c.Rollback(t.Context()))
		})
	}

	t.Run("should refuse to drop the last unique index of the columns that a key references, and drop it once another holds them", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		d.run("create table c (k int primary key, a int references p (u))" + tail).ok()
		_, err := d.i.c.Exec(t.Context(), "drop index pu")
		e, ok := errors.AsType[*stmt.NotSupportedError](err)
		is.True(t, ok)
		is.Equal(t, "DROP INDEX of the unique index of the columns that a FOREIGN KEY of c references; first write another CREATE UNIQUE INDEX on them, or drop c", e.What)
		is.Equal(t, 11, e.Offset)
		d.run("create unique index pu2 on p (u desc)").ok()
		d.run("drop index pu").ok()
		d.run("insert into p values (1, 1, 'a', 1, 1, 1.0)").ok()
		d.run("insert into c values (1, 1)").ok()
		d.run("insert into c values (2, 2)").is(keyFailed)
		d.run("drop table c").ok()
		d.run("drop index pu2").ok()
		d.same()
	})

	t.Run("should drop a table that references itself, and a child and then its parent", func(t *testing.T) {
		d := newDuo(t, 0, foreignTables...)
		// SQLite counts the rows of a table that is dropped if a foreign key references it, as a delete of
		// them would, and s4ql leaves the count as any DROP TABLE does.
		is.Equal(t, "", d.o.run(t, "drop table t").err)
		changes, _ := d.o.changes(t)
		is.Equal(t, int64(3), changes)
		is.Equal(t, "", d.i.exec("drop table t").err)
		is.Equal(t, int64(6), d.i.changes)
		d.run("insert into n values (9, 1)").ok()
		d.run("drop table p").is("not supported")
		for _, name := range []string{"g", "s", "n", "c", "p"} {
			d.run("drop table " + name).ok()
		}
		is.Equal(t, "", d.same())
	})
}

func TestEngine_foreignKeyEvent(t *testing.T) {
	t.Run("should log the rows that the actions of a delete changed, for a table that a key with an action references", func(t *testing.T) {
		h := &events{}
		options := forward()
		options.Logger = slog.New(h)
		i := newInstance(t, options)
		for _, s := range foreignTables {
			is.Equal(t, "", i.exec(s).err, s)
		}
		const none = "<none>"
		for _, c := range []struct{ src, rows, cascaded, nulled, code string }{
			{"delete from p where id = 1", "1", "5", "2", none},
			{"delete from p where id = 1", "0", "0", "0", none},
			{"delete from p", "0", "0", "0", "787"},
			{"delete from p where id = 2 returning id", "1", "2", "0", none},
			{"delete from n", "2", none, none, none},
			{"insert into n values (1, 1)", "0", none, none, "787"},
			{"update p set id = 1", "0", none, none, "1555"},
		} {
			_, _ = i.c.Exec(t.Context(), c.src)
			e, _ := h.last(t)
			var got []string
			for _, name := range []string{"statement.rows", "statement.delete.cascaded", "statement.delete.nulled", "sqlite.extended_code"} {
				v, ok := e[name]
				if !ok {
					v = none
				}
				got = append(got, v)
			}
			is.EqualSlice(t, []string{c.rows, c.cascaded, c.nulled, c.code}, got, c.src)
		}
	})
}

// TestEngine_foreignKeyRewrites follows what the refusal of each other form says to write, and compares the
// rows with those that SQLite's own form gives.
func TestEngine_foreignKeyRewrites(t *testing.T) {
	const tail = ") strict, without rowid"
	const parent = "create table p (id int primary key, u int unique" + tail
	const rows = "insert into p values (1, 10), (2, 20), (3, 30)"
	const children = "insert into c values (1, 1), (2, 1), (3, 2), (4, null)"
	child := func(references string) string {
		return "create table c (k int primary key, a int default 3 references p (id) " + references + tail
	}
	for _, c := range []struct {
		name, refused, what string
		// setup runs on both before the refused statement, which SQLite runs, with sqlite after it. s4ql runs
		// rewrite in its place, in one transaction.
		setup, sqlite, rewrite []string
	}{
		{"on delete restrict", child("on delete restrict"), "ON DELETE RESTRICT; ", []string{parent, rows},
			[]string{children, "delete from p where id = 1", "delete from p where id = 3"},
			[]string{child("on delete no action"), children, "-delete from p where id = 1", "delete from p where id = 3"}},
		{"on delete set default", child("on delete set default"), "ON DELETE SET DEFAULT; ", []string{parent, rows},
			[]string{children, "delete from p where id = 1"},
			[]string{child(""), children, "update c set a = 3 where a = 1", "delete from p where id = 1"}},
		{"on update no action", child("on update no action"), "ON UPDATE NO ACTION; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1", "update p set id = 9 where id = 3"},
			[]string{child(""), children, "-update p set id = 9 where id = 1", "update p set id = 9 where id = 3"}},
		{"on update restrict", child("on update restrict"), "ON UPDATE RESTRICT; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1", "update p set id = 9 where id = 3"},
			[]string{child(""), children, "-update p set id = 9 where id = 1", "update p set id = 9 where id = 3"}},
		{"on update cascade", child("on update cascade"), "ON UPDATE CASCADE; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "insert into p values (9, null)", "update c set a = 9 where a = 1", "delete from p where id = 1", "update p set u = 10 where id = 9"}},
		{"on update set null", child("on update set null"), "ON UPDATE SET NULL; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "update c set a = null where a = 1", "update p set id = 9 where id = 1"}},
		{"on update set default", child("on update set default"), "ON UPDATE SET DEFAULT; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "update c set a = 3 where a = 1", "update p set id = 9 where id = 1"}},
		{"deferrable initially deferred", child("deferrable initially deferred"), "DEFERRABLE INITIALLY DEFERRED; ", []string{parent},
			[]string{"begin", children, rows, "delete from p where id = 2", "delete from c where a = 2", "commit"},
			[]string{child(""), rows, children, "delete from c where a = 2", "delete from p where id = 2"}},
		{"deferrable for two rows that reference each other", "create table t (k int primary key, a int references t (k) deferrable initially deferred" + tail, "DEFERRABLE INITIALLY DEFERRED; ", nil,
			[]string{"begin", "insert into t values (1, 2)", "insert into t values (2, 1)", "commit"},
			[]string{"create table t (k int primary key, a int references t (k)" + tail, "insert into t values (1, null)", "insert into t values (2, 1)", "update t set a = 2 where k = 1"}},
		{"deferrable", child("deferrable"), "DEFERRABLE without INITIALLY DEFERRED; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"not deferrable", child("not deferrable"), "NOT DEFERRABLE; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"match", child("match full"), "MATCH; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"on insert", child("on insert cascade"), "ON INSERT of a FOREIGN KEY; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"two on delete", child("on delete set null on delete cascade"), "second ON DELETE of a FOREIGN KEY; ", []string{parent, rows},
			[]string{children, "delete from p where id = 1"}, []string{child("on delete cascade"), children, "delete from p where id = 1"}},
		{"a parent without its columns", "create table c (k int primary key, a int default 3 references p" + tail, "REFERENCES without the columns of the parent; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"a name", "create table c (k int primary key, a int default 3 constraint x references p (id)" + tail, "CONSTRAINT name of a FOREIGN KEY; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"a column named twice", "create table c (k int primary key, a int, foreign key (a, a) references q (x, y)" + tail, "column named twice in a FOREIGN KEY; ",
			[]string{"create table q (x int, y int, primary key (x, y), unique (x)" + tail, "insert into q values (1, 1)"}, []string{"insert into c values (1, 1)"},
			[]string{"create table c (k int primary key, a int, foreign key (a) references q (x)" + tail, "insert into c values (1, 1)"}},
		{"set null of a column that is not null", "create table c (k int primary key, a int not null references p (id) on delete set null" + tail, "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; ", []string{parent, rows},
			[]string{"insert into c values (1, 1), (2, 2)", "delete from p where id = 1", "delete from p where id = 3"},
			[]string{"create table c (k int primary key, a int not null references p (id)" + tail, "insert into c values (1, 1), (2, 2)", "-delete from p where id = 1", "delete from p where id = 3"}},
		{"two actions on one column", "create table c (k int primary key, a int references p (id) on delete cascade references q (id) on delete set null" + tail, "ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column; ",
			[]string{parent, rows, "create table q (id int primary key" + tail, "insert into q values (1), (2), (3)"},
			[]string{children, "delete from q where id = 1", "delete from p where id = 2"},
			[]string{"create table c (k int primary key, a int references p (id) on delete cascade references q (id)" + tail, children, "update c set a = null where a = 1", "delete from q where id = 1", "delete from p where id = 2"}},
		{"a parent that comes later", child(""), "FOREIGN KEY to the table p, which does not exist; ", nil, []string{parent, rows, children}, []string{parent, child(""), rows, children}},
		{"two tables that reference each other", "create table a (k int primary key, b int references b (k)" + tail, "FOREIGN KEY to the table b, which does not exist; ", nil,
			[]string{"create table b (k int primary key, a int references a (k)" + tail, "insert into a values (1, null)", "insert into b values (1, 1)", "update a set b = 1"},
			[]string{"create table a (k int primary key" + tail, "create table b (k int primary key, a int references a (k)" + tail, "alter table a add column b int references b (k)", "insert into a values (1, null)", "insert into b values (1, 1)", "update a set b = 1"}},
		{"a parent whose columns are not unique", "create table c (k int primary key, a int references q (x)" + tail, "FOREIGN KEY to columns of the table q that are not unique together; ", []string{"create table q (k int primary key, x int" + tail},
			[]string{"create unique index qx on q (x)", "insert into q values (1, 1)", "insert into c values (1, 1)"},
			[]string{"create unique index qx on q (x)", "create table c (k int primary key, a int references q (x)" + tail, "insert into q values (1, 1)", "insert into c values (1, 1)"}},
		{"a key to a column that another sets to null", "create table d (k int primary key, u int references c (u)" + tail, "FOREIGN KEY to the column u, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; ",
			[]string{parent, rows, "create table c (k int primary key, u int unique references p (id) on delete set null" + tail}, []string{"insert into c values (1, 1), (2, 2)", "delete from p where id = 1"},
			[]string{"drop table c", "create table c (k int primary key, u int unique references p (id)" + tail, "create table d (k int primary key, u int references c (u)" + tail, "insert into c values (1, 1), (2, 2)", "update c set u = null where u = 1", "delete from p where id = 1"}},
		{"drop a parent", "drop table p", "DROP TABLE of a table that a FOREIGN KEY references; ", []string{parent, child("on delete cascade")},
			[]string{parent, rows, children}, []string{"drop table c", "drop table p", parent, child("on delete cascade"), rows, children}},
		{"rename a parent", "alter table p rename to q", "ALTER TABLE RENAME TO; ", []string{parent, child(""), rows, children}, nil,
			[]string{"create table q (id int primary key, u int unique" + tail, "drop table c", "insert into q values (1, 10), (2, 20), (3, 30)", "drop table p", "create table c (k int primary key, a int default 3 references q (id)" + tail, children}},
		{"rename a column of a parent", "alter table p rename column id to pk", "ALTER TABLE RENAME COLUMN; ", []string{parent, child(""), rows, children}, nil,
			[]string{"drop table c", "drop table p", "create table p (pk int primary key, u int unique" + tail, rows, "create table c (k int primary key, a int default 3 references p (pk)" + tail, children}},
	} {
		t.Run("should do by the statements that the refusal says what SQLite does for "+c.name, func(t *testing.T) {
			i, o := newInstance(t, engine.Options{}), newOracle(t)
			for _, src := range c.setup {
				is.Equal(t, "", i.exec(src).err, src)
				is.Equal(t, "", o.run(t, src).err, src)
			}
			_, err := i.c.Exec(t.Context(), c.refused)
			e, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint(err))
			is.True(t, strings.HasPrefix(e.What, c.what), e.What)

			for n, src := range append([]string{c.refused}, c.sqlite...) {
				err := o.run(t, src).err
				is.True(t, n > 0 || err == "", err)
			}
			is.NotError(t, i.c.Begin(t.Context()))
			for _, src := range c.rewrite {
				src, fails := strings.CutPrefix(src, "-")
				want := ""
				if fails {
					want = keyFailed
				}
				is.Equal(t, want, i.exec(src).err, src)
			}
			is.NotError(t, i.c.Commit(t.Context()))
			var texts [2][]string
			for n, state := range []string{o.state(t), i.state()} {
				for line := range strings.Lines(state) {
					if !strings.Contains(line, " references ") {
						texts[n] = append(texts[n], line)
					}
				}
			}
			is.EqualSlice(t, texts[0], texts[1])
		})
	}
}
