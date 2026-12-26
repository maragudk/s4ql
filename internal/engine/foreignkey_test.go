package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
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
				"delete the rows that reference them, or set their columns to NULL or to those of another row: t (next) REFERENCES t (k), t (up) REFERENCES t (k)"},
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
		{"create table c (k int primary key, a int, b int, foreign key (a, b) references zz (id, x))" + tail, "FOREIGN KEY to the table zz, which does not exist; create it first, and where the two reference each other, one of the two keys must have one column that is not in the PRIMARY KEY, since only such a key can be added later, with ALTER TABLE ADD COLUMN", "zz"},
		{"create table c (k int primary key references zz (id))" + tail, "FOREIGN KEY to the table zz, which does not exist; create it first, and where the two reference each other, one of the two keys must have one column that is not in the PRIMARY KEY, since only such a key can be added later, with ALTER TABLE ADD COLUMN", "zz"},
		{"create table c (k int primary key, a int references p (zz))" + tail, "FOREIGN KEY to the column zz, which the table p does not have; name columns of its PRIMARY KEY or of a UNIQUE", "zz"},
		{"create table c (k int primary key, a int references p (w))" + tail, "FOREIGN KEY to columns of the table p that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "p (w)"},
		{"create table c (k int primary key, a int references p (x))" + tail, "FOREIGN KEY to columns of the table p that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "p (x)"},
		{"create table c (k int primary key, a int, foreign key (k, a) references p (id, u))" + tail, "FOREIGN KEY to columns of the table p that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "p (id"},
		{"create table c (k int primary key, a int references c (a))" + tail, "FOREIGN KEY to columns of the table c that are not unique together; reference its PRIMARY KEY or all columns of a UNIQUE, or first write CREATE UNIQUE INDEX on them", "c (a)"},
		{"create table c (k int primary key, a text references p (id))" + tail, "FOREIGN KEY from the column a of the type TEXT to id of the type INT; give the two the same type", "id)"},
		{"create table c (k int primary key, a int references p (r))" + tail, "FOREIGN KEY from the column a of the type INT to r of the type REAL; give the two the same type", "r))"},
		{"create table c (k int primary key, a int references q (z))" + tail, "FOREIGN KEY to the column z, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before a DELETE that does not read the columns of that FOREIGN KEY, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE", "q (z)"},
		{"create table c (k int primary key, a int unique references p (id) on delete set null, b int references c (a))" + tail, "FOREIGN KEY to the column a, which ON DELETE SET NULL of another FOREIGN KEY sets to NULL; leave that action out, and before a DELETE that does not read the columns of that FOREIGN KEY, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE", "c (a)"},
		{"drop table p", "DROP TABLE of a table that a FOREIGN KEY references; drop q first, and to make this table again and keep the rows, in one transaction read those of both, drop q and then this table, create this table with its indexes and then q, and insert the rows in that order", "p"},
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

func TestEngine_foreignKeyMiscounted(t *testing.T) {
	const tail = ") strict, without rowid"
	for _, test := range []struct {
		name  string
		setup []string
		src   string
	}{
		{"a row whose key does not change, and still references itself",
			[]string{"create table t (k int primary key, u int, a int, unique (k, u), foreign key (a, k) references t (u, k)" + tail, "insert into t values (3, 1, 1), (4, 0, 0)"},
			"update t set u = 0"},
		{"a row that comes to reference itself",
			[]string{"create table t (k int primary key references t (u), u int unique, v int" + tail, "insert into t values (1, 2, 9), (2, 1, 2)"},
			"update t set u = v"},
	} {
		t.Run("should fail for a row without its parent that SQLite's count misses, beside "+test.name, func(t *testing.T) {
			d := newDuo(t, 0, test.setup...)
			before := d.same()
			is.Equal(t, keyFailed, d.i.exec(test.src).err)
			want, miscount := d.o.runKeyed(t, stmtOf(test.src), test.src)
			is.Equal(t, keyFailed, want.err)
			is.Equal(t, missedKey, miscount)
			is.Equal(t, before, d.same())
			is.Equal(t, "", d.o.run(t, test.src).err)
			is.Equal(t, 1, len(d.o.run(t, "pragma foreign_key_check").rows))
		})
	}

	for _, test := range []struct{ name, rows, src string }{
		{"an update that changes no value", "(1, 1, 1, 1), (2, 2, 2, 1)", "update t set u = v"},
		{"an update of a row that no other references", "(1, 4, 1, 2), (2, 2, 2, 2)", "update t set u = v"},
		{"an upsert", "(1, 1, 1, 1), (2, 2, 2, 1)", "insert into t values (1, 1, 1, 1), (2, 2, 2, 1) on conflict (k) do update set u = v"},
	} {
		t.Run("should run what leaves every row its parent and SQLite's count refuses: "+test.name, func(t *testing.T) {
			d := newDuo(t, 0, "create table t (k int primary key, u int unique, v int, d int references t (u)"+tail, "insert into t values "+test.rows)
			is.Equal(t, keyFailed, d.o.run(t, test.src).err)
			is.Equal(t, "", d.i.exec(test.src).err)
			want, miscount := d.o.runKeyed(t, stmtOf(test.src), test.src)
			is.Equal(t, "", want.err)
			is.Equal(t, mendedKey, miscount)
			changes, _ := d.o.changes(t)
			is.Equal(t, changes, d.i.changes)
			d.same()
		})
	}
}

// foreignReplay runs the writes of the sequence of the profile of foreign keys with the seed on an instance and,
// if it has no planted bug, on SQLite, in transactions that commit and that roll back and alone, and replays the
// log onto the cache that the instance had at some point and into an empty one. It gives how the tables differ
// between the instance, SQLite, and each replay, or which row of a cache lacks its parent, or "".
func foreignReplay(t *testing.T, seed uint64, engineBug string, coreBugs ...string) string {
	t.Helper()
	var options engine.Options
	if engineBug != "" {
		options.Plant(engineBug)
	}
	i := newInstanceDirected(t, options, 0, seed)
	defer i.close()
	planted := engineBug != "" || coreBugs != nil
	if i.planted, i.coreBugs = planted, coreBugs; coreBugs != nil {
		i.restart(true, options)
	}
	o := newOracle(t)
	defer o.close()
	q := newSequence(t, seed)
	r := q.Stream("transactions")
	kept := filepath.Join(i.dir, "kept.db")
	keep := func() {
		i.close()
		is.NotError(t, copyCache(i.path, kept))
		i.open(false, options)
	}
	keep()
	open := false
	for range 50 {
		switch n := r.IntN(12); {
		case !open && n < 3:
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", o.run(t, "begin").err)
			open = true
		case !open && n == 3:
			keep()
		case open && n == 4:
			is.NotError(t, i.c.Rollback(t.Context()))
			is.Equal(t, "", o.run(t, "rollback").err)
			open = false
		case open && n < 7:
			is.NotError(t, i.c.Commit(t.Context()))
			is.Equal(t, "", o.run(t, "commit").err)
			open = false
		}
		c := q.Next()
		if c.Query {
			// A statement with RETURNING runs as any other, and a select changes nothing.
			if s, _ := stmt.Check(c.Src); s == nil {
				continue
			} else if _, ok := s.(*stmt.Select); ok {
				continue
			}
		}
		srcs := []string{c.Src}
		if parts, err := stmt.Split(c.Src); err == nil && len(parts) > 1 {
			srcs = nil
			for _, part := range parts {
				srcs = append(srcs, c.Src[part.Span.Start:part.Span.End])
			}
		}
		for _, src := range srcs {
			i.queryValues(src, values(c.Args))
			if s, _ := stmt.Check(src); s != nil && !planted {
				o.keyed(t, s, src, oracleArgs(c.Args), false)
			}
		}
	}
	if open {
		if err := i.c.Commit(t.Context()); err != nil && planted {
			// The core refuses to commit a row without its parent.
			return err.Error()
		} else {
			is.NotError(t, err)
		}
		is.Equal(t, "", o.run(t, "commit").err)
	}
	live := i.state()
	if want := o.state(t); !planted && live != want {
		return fmt.Sprintf("the instance holds\n%v\nand SQLite\n%v", live, want)
	}
	last := i.path
	for _, path := range []string{last, kept, ""} {
		i.close()
		if i.path = path; path != last {
			i.open(false, options)
			if got := i.state(); got != live {
				return fmt.Sprintf("the instance holds\n%v\nand after a replay, into an empty cache: %v,\n%v", live, path == "", got)
			}
			i.close()
		}
		faults, err := integrityCheck(i.path)
		is.NotError(t, err)
		if len(faults) > 0 {
			return fmt.Sprintf("the cache %v: %v", path, strings.Join(faults, "; "))
		}
	}
	return ""
}

func TestEngine_foreignKeyReplay(t *testing.T) {
	n := uint64(*sequences)
	if slow() {
		n = 4
	}
	t.Run("should have the rows of SQLite and of the instance after replays onto a kept cache and into an empty one, each with its parent", func(t *testing.T) {
		for k := range n {
			seed := stmttest.ForeignKeys.Seed(3_000_000 + k)
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				is.Equal(t, "", foreignReplay(t, seed, ""))
			})
		}
	})

	t.Run("should keep whether each key was written on its column or after the columns, in an empty cache too", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range []string{
			"create table p (k int primary key, l int unique, unique (k, l)) strict, without rowid",
			"create table c (k int primary key references p (k), a int references p (l), b int, foreign key (b) references p (k), foreign key (a, b) references p (k, l)) strict, without rowid",
			"alter table c add column d int references p (l)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		constraints := func(d *core.DB) string {
			tx, err := d.Begin(t.Context())
			is.NotError(t, err)
			ct, err := tx.Table(t.Context(), "c")
			is.NotError(t, err)
			is.NotError(t, tx.Rollback(t.Context()))
			var ks []string
			for _, k := range ct.GetForeignKeys() {
				ks = append(ks, fmt.Sprint(k.GetColumns(), " ", k.GetTableConstraint()))
			}
			return strings.Join(ks, ", ")
		}
		const want = "[0] false, [1] false, [2] true, [3] false, [1 2] true"
		is.Equal(t, want, constraints(i.d))
		i.restart(true, engine.Options{})
		is.Equal(t, want, constraints(i.d))
	})

	for _, bug := range []struct {
		engine string
		core   []string
		finds  string
	}{
		{"foreignActionsLost", []string{"cacheActs"}, "after a replay, "},
		{"", []string{"keysForgotten"}, "after a replay, "},
	} {
		t.Run(fmt.Sprint("should find the planted bugs ", bug.engine, " ", bug.core), func(t *testing.T) {
			found := 0
			for k := range uint64(20) {
				if failure := foreignReplay(t, stmttest.ForeignKeys.Seed(3_000_000+k), bug.engine, bug.core...); strings.Contains(failure, bug.finds) {
					found++
				}
			}
			t.Logf("%v of 20 sequences find it", found)
			is.True(t, found >= 2, fmt.Sprint(found))
		})
	}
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
		{"set null of a column that is not null, of a table that references itself", "create table t (k int primary key, up int not null references t (k) on delete set null" + tail, "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; ", nil,
			[]string{"insert into t values (1, 1), (2, 1), (3, 2)", "delete from t where k = 2"},
			[]string{"create table t (k int primary key, up int not null references t (k)" + tail, "insert into t values (1, 1), (2, 1), (3, 2)", "-delete from t where k = 2"}},
		{"rebuild a table that references itself", "alter table t rename column up to above", "ALTER TABLE RENAME COLUMN; ", []string{"create table t (k int primary key, up int references t (k)" + tail, "insert into t values (1, 2), (2, null)"}, nil,
			[]string{"create table t2 (k int primary key, up int" + tail, "insert into t2 select * from t", "drop table t", "create table t (k int primary key, above int references t (k)" + tail, "insert into t select * from t2", "drop table t2"}},
		{"rename a table that references itself", "alter table t rename to u", "ALTER TABLE RENAME TO; ", []string{"create table t (k int primary key, up int references t (k)" + tail, "insert into t values (1, 2), (2, null)"}, nil,
			[]string{"create table u (k int primary key, up int references u (k)" + tail, "insert into u select * from t", "drop table t"}},
		{"replace of a row that others reference", "insert or replace into p values (1, 11)", "INSERT OR REPLACE; ", []string{parent, rows, child("on delete cascade"), children, "create table s (k int primary key, a int references p (id) on delete set null" + tail, "insert into s values (1, 1), (2, 2)"}, nil,
			[]string{"delete from c where a = 1", "update s set a = null where a = 1", "insert into p values (1, 11) on conflict (id) do update set u = excluded.u"}},
		{"a key that replaces a row that others reference", "create table p (id int, u int, primary key (id) on conflict replace" + tail, "ON CONFLICT REPLACE in a PRIMARY KEY; ", nil,
			[]string{rows, child("on delete cascade"), children, "insert into p values (1, 11)"},
			[]string{"create table p (id int primary key, u int" + tail, rows, child("on delete cascade"), children, "delete from c where a = 1", "insert into p values (1, 11) on conflict (id) do update set u = excluded.u"}},
		{"on update no action", child("on update no action"), "ON UPDATE NO ACTION; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1", "update p set id = 9 where id = 3"},
			[]string{child(""), children, "-update p set id = 9 where id = 1", "update p set id = 9 where id = 3"}},
		{"on update restrict", child("on update restrict"), "ON UPDATE RESTRICT; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1", "update p set id = 9 where id = 3"},
			[]string{child(""), children, "-update p set id = 9 where id = 1", "update p set id = 9 where id = 3"}},
		{"on update cascade", child("on update cascade"), "ON UPDATE CASCADE; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "insert into p values (9, null)", "update c set a = 9 where a = 1", "delete from p where id = 1", "update p set u = 10 where id = 9"}},
		{"on update cascade of a value of a row whose other column is referenced too", child("on update cascade"), "ON UPDATE CASCADE; ", []string{parent, rows, "create table e (k int primary key, u int references p (u) on delete cascade" + tail, "insert into e values (1, 10)"},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "update c set a = null where a = 1", "update p set id = 9 where id = 1", "update c set a = 9 where k in (1, 2)"}},
		{"on update cascade of the key of a row that references itself", "create table t (k int primary key, up int references t (k) on update cascade" + tail, "ON UPDATE CASCADE; ", nil,
			[]string{"insert into t values (1, 1), (2, 1)", "update t set k = 9 where k = 1"},
			[]string{"create table t (k int primary key, up int references t (k)" + tail, "insert into t values (1, 1), (2, 1)", "update t set up = null where up = 1", "update t set k = 9 where k = 1", "update t set up = 9 where k in (9, 2)"}},
		{"on update set null", child("on update set null"), "ON UPDATE SET NULL; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "update c set a = null where a = 1", "update p set id = 9 where id = 1"}},
		// Found by the review of 2026-12-25: the condition of the update is read before the columns are set to
		// NULL, and the columns stay where the update gives the value that the row has.
		{"on update set null of an update that reads the columns", child("on update set null"), "ON UPDATE SET NULL; leave it out, and before an UPDATE that gives the value a new one, and neither sets nor reads the referencing columns itself, ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id in (select a from c where k = 1)"},
			[]string{child(""), children, "update c set a = null where a = 1", "update p set id = 9 where id = 1"}},
		{"on update set null of an update to the same value", child("on update set null"), "ON UPDATE SET NULL; leave it out, and before an UPDATE that gives the value a new one, ", []string{parent, rows},
			[]string{children, "update p set id = 1, u = 11 where id = 1"},
			[]string{child(""), children, "update p set id = 1, u = 11 where id = 1"}},
		{"on update cascade of an update that reads the columns", "create table t (k int primary key, up int references t (k) on update cascade" + tail, "ON UPDATE CASCADE; leave it out, and to change a value that rows reference, with an UPDATE that neither sets nor reads the referencing columns itself, ", nil,
			[]string{"insert into t values (1, 1), (2, 1)", "update t set k = 9 where up = 1 and k = 1"},
			[]string{"create table t (k int primary key, up int references t (k)" + tail, "insert into t values (1, 1), (2, 1)", "update t set up = null where up = 1", "update t set k = 9 where k = 1", "update t set up = 9 where k in (9, 2)"}},
		// The advice does not hold for this update, as the message says: its last step would make the row 9
		// reference itself, so the last statement here changes the row 2 alone.
		{"on update cascade of an update that sets the column", "create table t (k int primary key, up int references t (k) on update cascade" + tail, "ON UPDATE CASCADE; leave it out, and to change a value that rows reference, with an UPDATE that neither sets nor reads the referencing columns itself, ", nil,
			[]string{"insert into t values (1, 1), (2, 1)", "update t set k = 9, up = null where k = 1"},
			[]string{"create table t (k int primary key, up int references t (k)" + tail, "insert into t values (1, 1), (2, 1)", "update t set up = null where up = 1", "update t set k = 9, up = null where k = 1", "update t set up = 9 where k = 2"}},
		{"on delete set default of a delete that reads the columns", "create table t (k int primary key, up int default 5 references t (k) on delete set default" + tail, "ON DELETE SET DEFAULT; leave it out, and before a DELETE that does not read the referencing columns, ", nil,
			[]string{"insert into t values (1, 1), (2, 1), (3, 2), (5, 5)", "delete from t where up = 1"},
			[]string{"create table t (k int primary key, up int default 5 references t (k)" + tail, "insert into t values (1, 1), (2, 1), (3, 2), (5, 5)", "update t set up = 5 where up in (1, 2)", "delete from t where k in (1, 2)"}},
		{"or fail of a row that references a later one", "insert or fail into t values (1, 2), (2, null)", "INSERT OR FAIL; if no row references a later one of the INSERT, ", []string{"create table t (k int primary key, up int references t (k)" + tail}, nil,
			[]string{"-insert into t values (1, 2)", "insert into t values (1, 2), (2, null)"}},
		{"on update set default", child("on update set default"), "ON UPDATE SET DEFAULT; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1"},
			[]string{child(""), children, "update c set a = null where a = 1", "update p set id = 9 where id = 1", "update c set a = 3 where k in (1, 2)"}},
		// Found by the review of 2026-12-25: only the update gives the parent the value of the default.
		{"on update set default whose default the update gives to the parent", child("on update set default"), "ON UPDATE SET DEFAULT; ", []string{parent, "insert into p values (1, 10), (2, 20)"},
			[]string{children, "update p set id = 3 where id = 1"},
			[]string{child(""), children, "update c set a = null where a = 1", "update p set id = 3 where id = 1", "update c set a = 3 where k in (1, 2)"}},
		{"on update set default of a column that is not null", "create table c (k int primary key, a int not null default 3 references p (id) on update set default" + tail, "ON UPDATE SET DEFAULT; ", []string{parent, rows},
			[]string{"insert into c values (1, 1), (2, 2)", "update p set id = 9 where id = 1"},
			[]string{"create table c (k int primary key, a int not null default 3 references p (id)" + tail, "insert into c values (1, 1), (2, 2)", "update c set a = 3 where a = 1", "update p set id = 9 where id = 1"}},
		{"deferrable initially deferred", child("deferrable initially deferred"), "DEFERRABLE INITIALLY DEFERRED; ", []string{parent},
			[]string{"begin", children, rows, "delete from p where id = 2", "delete from c where a = 2", "commit"},
			[]string{child(""), rows, children, "delete from c where a = 2", "delete from p where id = 2"}},
		{"deferrable for two rows that reference each other", "create table t (k int primary key, a int references t (k) deferrable initially deferred" + tail, "DEFERRABLE INITIALLY DEFERRED; ", nil,
			[]string{"begin", "insert into t values (1, 2)", "insert into t values (2, 1)", "commit"},
			[]string{"create table t (k int primary key, a int references t (k)" + tail, "insert into t values (1, 2), (2, 1)"}},
		{"deferrable", child("deferrable"), "DEFERRABLE without INITIALLY DEFERRED; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"not deferrable", child("not deferrable"), "NOT DEFERRABLE; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"match", child("match full"), "MATCH; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"on insert", child("on insert cascade"), "ON INSERT of a FOREIGN KEY; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"two on delete", child("on delete set null on delete cascade"), "second ON DELETE of a FOREIGN KEY; ", []string{parent, rows},
			[]string{children, "delete from p where id = 1"}, []string{child("on delete cascade"), children, "delete from p where id = 1"}},
		{"a parent without its columns", "create table c (k int primary key, a int default 3 references p" + tail, "REFERENCES without the columns of the parent; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"a name", "create table c (k int primary key, a int default 3 constraint x references p (id)" + tail, "CONSTRAINT name of a FOREIGN KEY; ", []string{parent, rows}, []string{children}, []string{child(""), children}},
		{"a column named twice", "create table c (k int primary key, a int, foreign key (a, a) references q (x, y)" + tail, "column named twice in a FOREIGN KEY; ",
			[]string{"create table q (x int, y int, primary key (x, y)" + tail, "insert into q values (1, 1), (1, 2)"}, []string{"alter table c add column b int", "insert into c values (1, 1, 1)", "insert into c values (2, 2, 2)"},
			[]string{"create table c (k int primary key, a int, b int, foreign key (a, b) references q (x, y)" + tail, "insert into c values (1, 1, 1)", "-insert into c values (2, 2, 2)"}},
		{"set null of a column that is not null", "create table c (k int primary key, a int not null references p (id) on delete set null" + tail, "ON DELETE SET NULL of a column that is NOT NULL or in the PRIMARY KEY; ", []string{parent, rows},
			[]string{"insert into c values (1, 1), (2, 2)", "delete from p where id = 1", "delete from p where id = 3"},
			[]string{"create table c (k int primary key, a int not null references p (id)" + tail, "insert into c values (1, 1), (2, 2)", "-delete from p where id = 1", "delete from p where id = 3"}},
		{"two actions on one column", "create table c (k int primary key, a int references p (id) on delete cascade references q (id) on delete set null" + tail, "ON DELETE SET NULL and another action of two FOREIGN KEYs with the same column; leave ON DELETE SET NULL out, and if no DELETE reaches a row by both, before a DELETE that does not read its columns, in the same transaction, set them to NULL in the rows that reference a deleted row by that FOREIGN KEY, with an UPDATE",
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
		{"rename a parent", "alter table p rename to q", "ALTER TABLE RENAME TO; ", []string{parent, child(""), "create unique index ca on c (a, k)", "create table g (k int primary key, c int references c (k)" + tail, rows, children, "insert into g values (1, 4), (2, null)"}, nil,
			[]string{"create table g2 (k int primary key, c int" + tail, "insert into g2 select * from g", "drop table g", "create table c2 (k int primary key, a int default 3" + tail, "insert into c2 select * from c", "drop table c", "create table q (id int primary key, u int unique" + tail, "insert into q select * from p", "drop table p", "create table c (k int primary key, a int default 3 references q (id)" + tail, "insert into c select * from c2", "drop table c2", "create unique index ca on c (a, k)", "create table g (k int primary key, c int references c (k)" + tail, "insert into g select * from g2", "drop table g2"}},
		{"rename a column of a parent", "alter table p rename column id to pk", "ALTER TABLE RENAME COLUMN; ", []string{parent, child(""), rows, children}, nil,
			[]string{"create table c2 (k int primary key, a int default 3" + tail, "insert into c2 select * from c", "drop table c", "create table p2 (id int primary key, u int unique" + tail, "insert into p2 select * from p", "drop table p",
				"create table p (pk int primary key, u int unique" + tail, "insert into p select * from p2", "drop table p2", "create table c (k int primary key, a int default 3 references p (pk)" + tail, "insert into c select * from c2", "drop table c2"}},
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
					// An ALTER TABLE keeps the foreign keys, and the other rewrites change them.
					if strings.HasPrefix(c.refused, "alter") || !strings.Contains(line, " references ") {
						texts[n] = append(texts[n], line)
					}
				}
			}
			is.EqualSlice(t, texts[0], texts[1])
		})
	}
}

// TestEngine_updateRestrict shows what the refusal of ON UPDATE RESTRICT says of the key without it: that it
// lets an update change a value together with all that reference it, or give the value to another row, for
// which SQLite fails under RESTRICT, and that it fails for every other update that RESTRICT refuses.
func TestEngine_updateRestrict(t *testing.T) {
	const table = "create table t (k int primary key, v int unique, up int references t (v)%v) strict, without rowid"
	i := newInstance(t, engine.Options{})
	is.Equal(t, "s4ql: not supported: ON UPDATE RESTRICT; leave it out, which also refuses to change a value that others reference, but looks for them at the end of the statement, so that an UPDATE may change a value together with all that reference it, or give the value to another row (at offset 73)",
		i.exec(fmt.Sprintf(table, " on update restrict")).message)
	for _, c := range []struct{ name, rows, update, want string }{
		{"a value and the row that references it", "(1, 1, null), (2, 2, 1)", "update t set v = v + 10, up = up + 10", ""},
		{"a value that another row takes", "(1, 2, null), (2, 1, null), (3, 5, 2)", "update t set v = v + 1 where k < 3", ""},
		{"a value that is gone", "(1, 1, null), (2, 2, 1)", "update t set v = 9 where k = 1", keyFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDuo(t, 0, fmt.Sprintf(table, ""), "insert into t values "+c.rows)
			d.run(c.update).is(c.want)
			d.same()
			o := newOracle(t)
			for _, src := range []string{fmt.Sprintf(table, " on update restrict"), "insert into t values " + c.rows} {
				is.Equal(t, "", o.run(t, src).err, src)
			}
			is.Equal(t, "19/1811: FOREIGN KEY constraint failed", o.run(t, c.update).err)
		})
	}
}

// The kinds of the statements whose broken keys SQLite miscounts, as [oracle.runKeyed] says.
const (
	missedKey  = "foreign keys: SQLite's count of broken keys misses a row without its parent, which its own check finds"
	mendedKey  = "foreign keys: SQLite's count of broken keys refuses an update after which every row has its parent"
	recounting = "foreign keys: DROP TABLE of a table that references itself, after which SQLite counts its rows"
)

// runKeyed is [oracle.run] of the write s with the text src, whose answer is `FOREIGN KEY constraint failed` where
// the statement leaves a row without its parent, and only there. SQLite counts such rows as it goes, and counts
// wrong for an update of a referenced column of a table that references itself which sets no column that
// references: it then writes the new row over the old, and counts a row that references itself, before or after,
// twice. Its count can hide another row, which `pragma foreign_key_check` finds, and can be more than there are,
// as it is not for the same statement that also sets a referencing column to itself. For those, runKeyed gives
// the kind of the miscount, and SQLite's database is as after a right count.
func (o *oracle) runKeyed(t testing.TB, s stmt.Statement, src string, args ...any) (want answer, miscount string) {
	t.Helper()
	before, _ := o.changes(t)
	is.Equal(t, "", o.run(t, "savepoint s4ql_keys").err)
	orphans := func() bool { return len(o.runAsWritten(t, "pragma foreign_key_check").rows) > 0 }
	want = o.run(t, src, args...)
	after, _ := o.changes(t)
	if want.err == "" && orphans() {
		is.Equal(t, "", o.run(t, "rollback to s4ql_keys").err)
		want, after, miscount = answer{err: keyFailed}, 0, missedKey
	} else if counted := stmttest.CountedRight(s, src, keyed{t, o}); want.err == keyFailed && counted != "" {
		if right := o.run(t, counted, args...); right.err == "" {
			is.True(t, !orphans(), "a row lacks its parent after "+counted)
			want, miscount = right, mendedKey
			after, _ = o.changes(t)
		}
	}
	is.Equal(t, "", o.run(t, "release s4ql_keys").err)
	if want.err != "" && !strings.HasPrefix(want.err, "19/") {
		after = before
	}
	o.setChanges(t, after)
	return want, miscount
}

// keyed is SQLite's database as [stmttest.ForeignSchema] reads it.
type keyed struct {
	t testing.TB
	o *oracle
}

func (k keyed) Columns(name string) (string, []stmttest.TableColumn) { return k.o.columns(k.t, name) }

func (k keyed) UniqueSets(table string, columns []stmttest.TableColumn) []stmttest.UniqueSet {
	return k.o.uniqueSets(k.t, table, columns)
}

func (k keyed) IndexTable(name string) string {
	k.t.Helper()
	rows := k.o.runAsWritten(k.t, "select tbl_name from sqlite_schema where type = 'index' and name = ? collate nocase", name).rows
	if len(rows) == 0 {
		return ""
	}
	return unquoted(k.t, rows[0])
}

func (k keyed) Keys() []stmttest.TableKey {
	k.t.Helper()
	s, err := k.o.c.Prepare(stmttest.KeysQuery)
	is.NotError(k.t, err)
	defer func() { is.NotError(k.t, s.Finalize()) }()
	var keys []stmttest.TableKey
	for {
		ok, err := s.Step()
		is.NotError(k.t, err)
		if !ok {
			return keys
		}
		keys = stmttest.AddKeyColumn(keys, s.ColumnText(0), s.ColumnText(1), int(s.ColumnInt64(2)), int(s.ColumnInt64(3)), int(s.ColumnInt64(4)), s.ColumnText(5))
	}
}

// rowCount is the number of rows of all tables in SQLite's database.
func (o *oracle) rowCount(t testing.TB) (n int64) {
	t.Helper()
	for _, name := range o.runAsWritten(t, "select name from sqlite_schema where type = 'table'").rows {
		count, err := strconv.ParseInt(o.runAsWritten(t, "select count(*) from "+stmttest.Quote(unquoted(t, name))).rows[0], 10, 64)
		is.NotError(t, err)
		n += count
	}
	return n
}

// keyedRun is what a statement of the profile of foreign keys does in SQLite.
type keyedRun struct {
	want answer
	// rule is what refuses the statement, as [stmttest.KeyRefusal] says, and then it does not run.
	rule string
	// kind names what a write does with the foreign keys, and how it ends, or is "".
	kind string
	// acts reports whether the statement is a delete from a table that a key with an action references, and
	// cascaded and nulled are the rows that the actions deleted, and set to NULL.
	acts             bool
	cascaded, nulled int64
	// miscount is what [oracle.runKeyed] says of SQLite's count of broken keys, and recounted is set where
	// SQLite counts the rows of a table that it drops.
	miscount  string
	recounted bool
}

// keyed runs the statement s, or nil, of the text src on SQLite, unless s4ql refuses it by its rules. SQLite's
// count of changes is then what s4ql gives.
func (o *oracle) keyed(t testing.TB, s stmt.Statement, src string, args []any, readOnly bool) keyedRun {
	t.Helper()
	k := keyedRun{}
	switch s.(type) {
	case *stmt.DropTable, *stmt.DropIndex:
		// A read-only transaction refuses them for that before it looks for the keys.
		if readOnly {
			break
		}
		k.rule = stmttest.KeyRefusal(s, keyed{t, o})
	default:
		k.rule = stmttest.KeyRefusal(s, keyed{t, o})
	}
	if k.rule != "" {
		return k
	}
	var table stmt.Name
	switch s := s.(type) {
	case *stmt.Insert:
		table = s.Table
	case *stmt.Update:
		table = s.Table
	case *stmt.Delete:
		table = s.Table
	default:
		before, _ := o.changes(t)
		k.want = o.run(t, src, args...)
		if _, ok := s.(*stmt.DropTable); ok {
			// SQLite deletes the rows of a table that a foreign key references before it drops it, and counts them.
			after, _ := o.changes(t)
			if k.recounted = after != before; k.recounted && readOnly {
				is.Equal(t, "", o.run(t, "pragma query_only = 0").err)
				defer func() { is.Equal(t, "", o.run(t, "pragma query_only = 1").err) }()
			}
			o.setChanges(t, before)
		}
		return k
	}
	name, columns := o.columns(t, table.Value)
	if name == "" || readOnly || o.prepare(t, src) != nil {
		k.want = o.run(t, src, args...)
		return k
	}
	keys := keyed{t, o}.Keys()
	k.kind = stmttest.ForeignKeyWrite(s, name, columns, keys)
	rows, total := o.rowCount(t), o.totalChanges(t)
	k.want, k.miscount = o.runKeyed(t, s, src, args...)
	changes, _ := o.changes(t)
	if _, ok := s.(*stmt.Delete); ok {
		k.acts = slices.ContainsFunc(keys, func(key stmttest.TableKey) bool {
			return strings.EqualFold(key.Parent, name) && key.OnDelete != stmt.NoAction
		})
		if k.want.err == "" {
			k.cascaded = rows - o.rowCount(t) - changes
			k.nulled = o.totalChanges(t) - total - changes - k.cascaded
		}
	}
	if k.kind == "" {
		return k
	}
	switch {
	case strings.Contains(k.want.err, ": "):
		k.kind += " that fails: " + uniqueKind(k.want.err)
	case k.want.err != "":
		k.kind += " that fails: " + k.want.err
	case changes == 0:
		k.kind += " that changes no row"
	case k.cascaded > 0 && k.nulled > 0:
		k.kind += " whose actions delete rows and set others to NULL"
	case k.cascaded > 0:
		k.kind += " whose actions delete rows"
	case k.nulled > 0:
		k.kind += " whose actions set rows to NULL"
	default:
		k.kind += " that changes rows"
	}
	return k
}

// totalChanges is SQLite's count of the rows that every statement changed, those of actions among them.
func (o *oracle) totalChanges(t testing.TB) int64 {
	t.Helper()
	n, err := strconv.ParseInt(o.runAsWritten(t, "select total_changes()").rows[0], 10, 64)
	is.NotError(t, err)
	return n
}

// readsHost matches a text that reads the clock or draws random bytes.
var readsHost = regexp.MustCompile(`(?i)\b(randomblob|strftime|date|time|datetime|julianday|unixepoch|current_\w+)\b`)

// fuzzKeyed is [pair.checkKeyed] for a call c of [FuzzSQL], and reports whether it held it: a statement that
// declares a foreign key, that changes the rows or the schema of a table with one, or that drops an index. It
// leaves to the other checks a statement that the engine refuses for its types or that fails with an error of
// evaluation, which the keys do not decide, and does not run one that reads the clock or draws random bytes,
// whose values would differ between the two, or that inserts the rows of a select that can
// give more than one, whose order can decide.
func (p *pair) fuzzKeyed(c stmttest.Call) (failure string, held bool) {
	t := p.t
	t.Helper()
	s, _ := stmt.Check(c.Src)
	var table stmt.Name
	var declares bool
	switch s := s.(type) {
	case *stmt.CreateTable:
		declares = s.ForeignKeys != nil
	case *stmt.AddColumn:
		table, declares = s.Table, s.ForeignKeys != nil
	case *stmt.DropTable:
		table = s.Table
	case *stmt.Insert:
		table = s.Table
	case *stmt.Update:
		table = s.Table
	case *stmt.Delete:
		table = s.Table
	case *stmt.DropIndex:
		table.Value = keyed{t, p.o}.IndexTable(s.Index.Value)
	}
	if !declares && !slices.ContainsFunc(keyed{t, p.o}.Keys(), func(k stmttest.TableKey) bool {
		return strings.EqualFold(k.Child, table.Value) || strings.EqualFold(k.Parent, table.Value)
	}) {
		return "", false
	}
	if readsHost.MatchString(c.Src) {
		p.y.excused("foreign keys: a statement of the fuzzer that reads the clock or draws random bytes")
		return "", true
	}
	if kind, _ := checkArguments(c, answer{}); kind != "" {
		return "", false
	}
	if stmttest.KeyRefusal(s, keyed{t, p.o}) == "" {
		is.NotError(t, p.i.c.Begin(t.Context()))
		got := p.i.queryValues(c.Src, values(c.Args))
		is.NotError(t, p.i.c.Rollback(t.Context()))
		if got.err == "not supported" || got.err == evaluationError {
			return "", false
		}
	}
	if insertsSelect(s) && p.o.prepare(t, c.Src) == nil && !p.readOnly {
		plan, err := selectedPlan(t, p.o, c.Src, s.(*stmt.Insert), oracleArgs(c.Args), 0, nil, nil)
		if errors.Is(err, stmttest.ErrSelectNotHeld) || errors.Is(err, stmttest.ErrNotHeld) {
			p.y.excused("foreign keys: an insert of the fuzzer of a select that the model does not hold")
			return "", true
		}
		if err != nil {
			return fmt.Sprintf("%q: the model of the insert: %v", c.Src, err), true
		}
		if slices.ContainsFunc(plan.Outcomes, func(o stmttest.SelectedOutcome) bool { return len(o.Rows) > 1 }) {
			p.y.excused("foreign keys: an insert of the fuzzer of a select that can give more than one row, whose order can decide")
			return "", true
		}
	}
	return p.checkKeyed(c), true
}

// keyedSchema reports whether the foreign keys of the moment can refuse the statement s for what it does to the
// schema: one that creates or drops a table, adds a column with a key, or drops an index.
func keyedSchema(s stmt.Statement) bool {
	switch s := s.(type) {
	case *stmt.CreateTable, *stmt.DropTable, *stmt.DropIndex:
		return true
	case *stmt.AddColumn:
		return s.ForeignKeys != nil
	}
	return false
}

// checkKeyed runs the call c of the profile of foreign keys, which is no select, on both instances of the pair
// and in SQLite, and compares what each gives: the rows of a RETURNING, the error with its offset, the count of
// changes, and the rows that the event says the actions of a delete changed. A statement on the schema that the
// foreign keys of the moment refuse must be refused as [stmttest.KeyRefusal] says, and no other.
func (p *pair) checkKeyed(c stmttest.Call) string {
	t := p.t
	t.Helper()
	s, _ := stmt.Check(c.Src)
	args := oracleArgs(c.Args)
	fail := func(format string, a ...any) string {
		return fmt.Sprintf("%q with the arguments %v: %v", c.Src, args, fmt.Sprintf(format, a...))
	}
	instances := []*instance{p.i, p.other}
	if p.walking || p.other == nil {
		// The other instance runs the whole text, after the instance has run its statements.
		instances = instances[:1]
	}
	var k keyedRun
	for n, i := range instances {
		if i.events != nil {
			i.events.keep(true)
		}
		var got answer
		if c.Query {
			got = i.queryValues(c.Src, values(c.Args))
		} else {
			got = i.execValues(c.Src, values(c.Args))
		}
		var event map[string]string
		if i.events != nil {
			event = i.events.keep(false)
		}
		count := func(string) {}
		if n == 0 {
			count = func(kind string) {
				p.count(map[bool]string{true: "alterdrop: ", false: "foreign keys: "}[p.drops] + kind)
			}
			p.last = got
			p.y.add(c.Src, got)
			if c.Refusal == "" {
				k = p.o.keyed(t, s, c.Src, args, p.readOnly)
			}
		}
		if failure := judgeAdvice(c, got, count); failure != "" {
			return fail("%v", failure)
		}
		if c.Refusal != "" {
			if m := syntaxOfNotSupported(t, p.empty, c.Src); m != "" {
				return fail("the engine does not support it, and SQLite gives %v", m)
			}
			continue
		}
		if k.rule != "" {
			if got.err != "not supported" || !strings.Contains(got.message, k.rule) {
				return fail("the engine gives %v (%q), and s4ql refuses it with %q", got, got.message, k.rule)
			}
			count("refused: " + k.rule)
			continue
		}
		want := k.want
		if !c.Query {
			want.columns, want.rows = "", nil
		}
		if got.String() != want.String() || got.offset != want.offset {
			return fail("the engine gives\n%v (%q at %v)\nand SQLite\n%v (at %v)", got, got.message, got.offset, want, want.offset)
		}
		if changes, _ := p.o.changes(t); i.changes != changes {
			return fail("the engine counts %v changes, and SQLite %v", i.changes, changes)
		}
		if k.kind != "" {
			count(k.kind)
		}
		if c.Follows != "" && got.err == "" {
			count("advice followed: " + c.Follows)
		}
		if event != nil && got.err == "" {
			deleted, acts := event["statement.delete.cascaded"]
			nulled, _ := strconv.ParseInt(event["statement.delete.nulled"], 10, 64)
			// A row that one action deletes and another sets to NULL is set to NULL only if that action comes first,
			// in the order of the actions, which SQLite does not promise.
			if off := nulled - k.nulled; acts != k.acts || acts && (deleted != fmt.Sprint(k.cascaded) || max(off, -off) > k.cascaded) {
				return fail("the event says that the actions deleted %q rows and set %q to NULL, and SQLite %v and %v", deleted, event["statement.delete.nulled"], k.cascaded, k.nulled)
			}
		}
	}
	switch {
	case c.Refusal != "" || k.rule != "":
		p.y.excused("a statement that s4ql refuses for a foreign key, checked against its rule")
		return ""
	case k.miscount != "":
		p.y.excused(k.miscount)
	case k.recounted:
		p.y.excused(recounting)
	}
	p.y.compared()
	p.prev, _ = p.o.changes(t)
	return ""
}
