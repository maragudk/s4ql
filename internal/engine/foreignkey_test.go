package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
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

// foreignStep runs src on the tables that setup makes, on the engine and on SQLite, alone and with RETURNING,
// requires that both give want, unless that is "not supported" of the engine, and that a replay gives the rows that
// both hold.
func foreignStep(t *testing.T, setup []string, src, want string) {
	t.Helper()
	d := newDuo(t, 0, setup...)
	d.run(src).is(want)
	state := d.same()
	is.True(t, strings.Contains(state, "s (y, x) references p (y, x) SET NULL"), state)
	if want == "not supported" {
		return
	}
	d.i.restart(true, engine.Options{})
	is.Equal(t, state, d.i.state(), "after a replay")

	d = newDuo(t, 0, setup...)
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
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) { foreignStep(t, foreignTables, c.src, c.want) })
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
			{"update p set id = 9 where id = 1", "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: c (a) REFERENCES p (id), n (a) REFERENCES p (id)"},
			{"update g set k = 9 where v = 1", "a row with the values must be in the table that is referenced when the statement ends: g (k) REFERENCES c (k)"},
			{"update t set k = 10 where k = 6", "before the values of a row go, " +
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

// cascadeTables holds the tables of the tests of ON UPDATE CASCADE. The table p has the key id, the unique (x, y), and
// the unique index pu on u. Its children are n, whose key has no action, c, o, whose key is its primary key and which q
// references in turn, s, whose key has two columns, and w, whose key is a part of its primary key. The tables t
// and m reference themselves, m by a part of its primary key.
var cascadeTables = []string{
	"create table p (id int primary key, x int, y text, u int, unique (x, y)) strict, without rowid",
	"create unique index pu on p (u)",
	"create table n (k int primary key, a int references p (id)) strict, without rowid",
	"create table c (k int primary key, a int not null references P (ID) on update cascade, v int unique) strict, without rowid",
	"create table o (a int primary key references p (id) on update cascade on delete cascade, v int) strict, without rowid",
	"create table q (k int primary key, a int references o (a) on update cascade on delete no action) strict, without rowid",
	"create table s (k int primary key, y text, x int, v int, foreign key (y, x) references p (y, x) on update cascade on delete set null) strict, without rowid",
	"create table w (a int, k int, u int references p (u) on update cascade, primary key (a, k), foreign key (a) references p (id) on update cascade) strict, without rowid",
	"create index wu on w (u)",
	"create table t (k int primary key, up int references t (k) on update cascade, v int) strict, without rowid",
	"create table m (o int, id int, up int, primary key (o, id), foreign key (o, up) references m (o, id) on update cascade) strict, without rowid",
	"insert into p values (1, 10, 'a', 100), (2, 20, 'b', 200), (3, 30, 'c', 300), (4, null, 'd', null), (5, 50, null, 500), (6, 60, 'f', 600)",
	"insert into n values (1, 3), (2, null)",
	"insert into c values (1, 1, 1), (2, 1, 2), (3, 2, 3)",
	"insert into o values (1, 1), (2, 2), (5, 5)",
	"insert into q values (1, 1), (2, 1), (3, 5), (4, null)",
	"insert into s values (1, 'a', 10, 1), (2, 'a', 10, 2), (3, null, 7, 3), (5, 'c', 30, 5)",
	"insert into w values (1, 1, 200), (1, 2, null), (2, 1, 200), (6, 2, 600)",
	"insert into t values (1, null, 1), (2, 1, 2), (3, 2, 3), (4, 4, 4), (5, 1, 5)",
	"insert into m values (1, 1, null), (1, 2, 1), (1, 3, 2), (2, 1, 1), (2, 2, 1)",
}

func TestEngine_foreignKeyCascades(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"update p set id = 9 where id = 1", ""},
		{"update p set id = 9 where id = 2", ""},
		{"update p set id = 9 where id = 3", keyFailed},
		{"update p set id = 9 where id = 4", ""},
		{"update p set id = 9 where id in (1, 3)", "19/1555: UNIQUE constraint failed: p.id"},
		{"update p set id = id + 10 where id <> 3", ""},
		{"update p set id = id - 1", ""},
		{"update p set id = id - 1 where id < 3", ""},
		{"update p set id = case id when 1 then 9 when 2 then 1 else id end where id < 3", ""},
		{"update p set id = id where id = 1", ""},
		{"update p set id = 1, u = 0 where id = 1", ""},
		{"update p set u = u + 1", ""},
		{"update p set u = null", ""},
		{"update p set u = 200 where id = 1", "19/2067: UNIQUE constraint failed: p.u"},
		{"update p set x = 11 where id = 1", ""},
		{"update p set x = 11, y = 'z' where id = 1", ""},
		{"update p set y = null where id = 1", ""},
		{"update p set x = null where id = 1", ""},
		{"update p set x = null where id = 3", ""},
		{"update p set x = 11, y = 'z', u = 1, id = 9 where id = 1", ""},
		{"update p set id = 9, x = null where id = 1", ""},
		{"update p set y = 'q'", ""},
		{"update p set x = 1, y = 'q'", "19/2067: UNIQUE constraint failed: p.x, p.y"},
		// The child and what it references change in one statement, or the child alone.
		{"update o set a = 6 where a = 1", ""},
		{"update o set a = 3 where a = 1", ""},
		{"update o set a = 7 where a = 1", keyFailed},
		{"update c set a = 7 where k = 1", keyFailed},
		{"update c set k = k + 10, a = 2", ""},
		{"update w set a = 2, k = 7 where k = 1 and a = 1", ""},
		// A row that references itself, a cycle, and rows that move while they are still to come.
		{"update t set k = 9 where k = 1", ""},
		{"update t set k = 9 where k = 4", ""},
		{"update t set k = 9, up = 9 where k = 4", ""},
		{"update t set k = 9, up = 4 where k = 4", ""},
		{"update t set k = 9, up = null where k = 1", ""},
		{"update t set k = 9, up = null where k = 4", ""},
		{"update t set k = k + 10", ""},
		{"update t set k = k + 10, up = up + 10", keyFailed},
		{"update t set k = k + 10, up = 1", keyFailed},
		{"update t set k = -k, v = up", ""},
		{"update t set k = k + 10, v = up + v", ""},
		{"update t set k = 1 where k = 2", "19/1555: UNIQUE constraint failed: t.k"},
		{"update m set o = 9 where o = 1 and id = 1", ""},
		{"update m set o = 9 where id = 1", "19/1555: UNIQUE constraint failed: m.o, m.id"},
		{"update m set o = 9 where o = 1 and id = 3", keyFailed},
		{"update m set o = 9", "not supported"},
		{"update m set o = 9 where o = 2", "not supported"},
		{"update m set id = id + 10", ""},
		{"update m set id = 9 where o = 1 and id = 2", ""},
		// Upserts, one row after another.
		{"insert into p values (8, 1, 'z', 100) on conflict (u) do update set id = 9", ""},
		{"insert into p values (9, 1, 'z', 100), (19, 2, 'z', 100) on conflict (u) do update set id = excluded.id, x = excluded.x", ""},
		{"insert into p values (1, 11, 'z', 100) on conflict (u) do update set x = excluded.x, y = excluded.y", ""},
		{"insert into p values (9, 11, 'z', 300) on conflict (u) do update set id = 9", keyFailed},
		{"insert into p values (1, 1, 'z', 1) on conflict (id) do nothing", ""},
		{"insert into p values (9, 1, 'z', 100), (8, 1, 'z', 200) on conflict (u) do update set id = excluded.id where x > 10", ""},
		{"insert into p values (9, 10, 'a', 1), (1, 7, 'z', 7) on conflict (x, y) do update set id = 9, u = excluded.u", ""},
		// Deletes have actions of their own.
		{"delete from p where id = 5", keyFailed},
		{"delete from p where id = 1", keyFailed},
		{"delete from o where a = 2", ""},
		{"delete from o where a = 1", keyFailed},
	} {
		t.Run("should give SQLite's answer, count, and rows for "+c.src, func(t *testing.T) { foreignStep(t, cascadeTables, c.src, c.want) })
	}

	t.Run("should cascade in the order of the keys, those of one table from the last declared to the first and with several columns first, and over the children of one key in the order of their primary key", func(t *testing.T) {
		const tail = ") strict, without rowid"
		for _, c := range []struct {
			name  string
			setup []string
			src   string
			want  string
		}{
			{"a parent whose new key another has", []string{
				"create table c (k int primary key, a int references p (id) on update cascade, u int, unique (a, u)" + tail,
				"insert into p values (1, 1), (9, 9)", "insert into c values (1, 1, 1), (2, 1, 2), (7, 9, 2)"},
				"update p set id = 9 where id = 1", "19/1555: UNIQUE constraint failed: p.id"},
			{"a child that gets the unique value of another", []string{
				"create unique index pi on p (id, u)",
				"create table c (k int primary key, a int, b int, unique (a), foreign key (a, b) references p (id, u) on update cascade" + tail,
				"insert into p values (1, 1)", "insert into c values (1, 1, 1), (2, 7, null)"},
				"update p set id = 7 where id = 1", "19/2067: UNIQUE constraint failed: c.a"},
			{"a child whose new primary key another child has", []string{
				"create unique index pi on p (id, u)",
				"create table c (a int primary key, b int, foreign key (a, b) references p (id, u) on update cascade" + tail,
				"insert into p values (1, 1)", "insert into c values (1, 1), (7, null)"},
				"update p set id = 7 where id = 1", "19/1555: UNIQUE constraint failed: c.a"},
			{"a unique value that a child before gives up", []string{
				"create table c (k int primary key, a int references p (id) on update cascade, b int unique references p (u) on update cascade" + tail,
				"insert into p values (1, 1), (2, 2)", "insert into c values (1, 1, 2), (2, 2, 1)"},
				"update p set u = u - 1", ""},
			{"a parent whose new unique value another has", []string{
				"create table c (k int primary key, b int unique references p (u) on update cascade, d int unique references p (id) on update cascade" + tail,
				"insert into p values (1, 1), (2, 2)", "insert into c values (1, 1, 2), (2, 2, 1)"},
				"update p set u = 3 - u, id = id + 10 where id = 1", "19/2067: UNIQUE constraint failed: p.u"},
			{"a child whose other column does not take NULL", []string{
				"create table c (k int primary key, a int not null references p (id) on update cascade, b int not null references p (u) on update cascade" + tail,
				"insert into p values (1, 1)", "insert into c values (1, 1, 1)"},
				"update p set id = 7, u = null", "19/1299: NOT NULL constraint failed: c.b"},
			{"the first column of a key of two that does not take NULL", []string{
				"create unique index pi on p (id, u)",
				"create table c (k int primary key, a int not null, b int not null, foreign key (b, a) references p (id, u) on update cascade" + tail,
				"insert into p values (1, 1)", "insert into c values (1, 1, 1)"},
				"update p set u = null", "19/1299: NOT NULL constraint failed: c.a"},
			{"a part of a primary key that does not take NULL", []string{
				"create table c (a int, k int, foreign key (a) references p (u) on update cascade, primary key (k, a)" + tail,
				"insert into p values (1, 1), (2, 2)", "insert into c values (1, 1), (2, 1)"},
				"update p set u = case u when 1 then null else 1 end", "19/1299: NOT NULL constraint failed: c.a"},
			{"a parent that fails after a cascade", []string{
				"create table c (k int primary key, a int references p (id) on update cascade" + tail,
				"insert into p values (1, 1), (2, 2), (12, 3)", "insert into c values (1, 1), (2, 2)"},
				"update p set id = id + 10 where id < 10", "19/1555: UNIQUE constraint failed: p.id"},
			{"two parents that swap their keys over a third", []string{
				"create table c (k int primary key, a int references p (id) on update cascade" + tail,
				"insert into p values (1, 1), (2, 2), (0, 0)", "insert into c values (1, 1), (2, 2), (3, 0)"},
				"update p set id = id - 1", ""},
		} {
			t.Run(c.name, func(t *testing.T) {
				d := newDuo(t, 0, append([]string{"create table p (id int primary key, u int unique" + tail}, c.setup...)...)
				before := d.same()
				d.begin()
				d.run(c.src).is(c.want)
				d.end(true)
				state := d.same()
				is.True(t, (state == before) == (c.want != ""))
				d.i.restart(true, engine.Options{})
				is.Equal(t, state, d.i.state())
			})
		}
	})

	t.Run("should go on through 1,000 rows and give SQLite's error for one more, and change nothing then", func(t *testing.T) {
		for _, n := range []int{999, 1000, 1001} {
			const tail = ", foreign key (o, up) references t (o, k) on update cascade) strict, without rowid"
			d := newDuo(t, 0, "create table g (o int primary key) strict, without rowid", "insert into g values (1)",
				"create table t (k int, o int, up int, primary key (o, k)"+tail)
			var rows []string
			for i := range n {
				up := fmt.Sprint(i - 1)
				if i == 0 {
					up = "null"
				}
				rows = append(rows, fmt.Sprintf("(%v, 1, %v)", i, up))
			}
			d.run("insert into t values " + strings.Join(rows, ", ")).ok()
			// The last row has no child, but SQLite does not look for one before it gives the error.
			want := ""
			if n > 1000 {
				want = "1/1: triggers nested too deep"
			}
			d.run("update t set o = 2 where k = 0").is(want)
			state := d.same()
			is.Equal(t, n <= 1000, strings.Contains(state, fmt.Sprintf("%v,2,%v", n-1, n-2)))
			if want == "" {
				continue
			}
			// The advice: the chain in two halves.
			d.begin()
			d.run("update t set up = null where k = 500").ok()
			d.run("update t set o = 2 where k = 0").ok()
			d.run("update t set o = 2 where k = 500").ok()
			d.run("update t set up = 499 where k = 500").ok()
			d.end(true)
			d.same()
		}
	})

	t.Run("should refuse an update whose cascade gives another key to a row that it has yet to change, and change the rows one at a time", func(t *testing.T) {
		d := newDuo(t, 0, cascadeTables...)
		before := d.same()
		_, err := d.i.c.Exec(t.Context(), "update m set o = o + 7 where id < 3")
		is.True(t, errors.Is(err, stmt.ErrNotSupported), fmt.Sprint(err))
		is.Equal(t, "s4ql: not supported: UPDATE of several rows of the table m where ON UPDATE CASCADE from one of them changes the primary key of another before the UPDATE comes to it, which SQLite then leaves out without an error; "+
			"in one transaction, UPDATE the rows one at a time, each by its primary key, which can have changed since the UPDATE before", err.Error())
		is.Equal(t, before, d.i.state())
		// SQLite changes two of the four rows that the WHERE finds, and leaves out the others.
		is.Equal(t, "", d.o.run(t, "savepoint s").err)
		is.Equal(t, "", d.o.run(t, "update m set o = o + 7 where id < 3").err)
		changes, _ := d.o.changes(t)
		is.Equal(t, int64(2), changes)
		is.Equal(t, "", d.o.run(t, "rollback to s").err)
		is.Equal(t, "", d.o.run(t, "release s").err)
		d.o.setChanges(t, d.i.changes)
		d.begin()
		for _, src := range []string{"update m set o = 8 where o = 1 and id = 1", "update m set o = 9 where o = 2 and id = 1"} {
			d.run(src).ok()
		}
		d.end(true)
		is.True(t, strings.Contains(d.same(), "\nm (o INT, id INT, up INT NULL, KEY o id): 8,1,null 8,2,1 8,3,2 9,1,1 9,2,1\n"))
	})

	t.Run("should read the rows of a subquery in SET before a cascade, and refuse a correlated one of a table that a cascade changes", func(t *testing.T) {
		d := newDuo(t, 0, cascadeTables...)
		d.run("update p set id = (select max(k) + 10 from c where a = 1) where id = 1").ok()
		d.same()
		d = newDuo(t, 0, cascadeTables...)
		d.run("update p set id = (select max(k) + 10 from n where n.a > p.id) where id = 1").ok()
		d.same()
		// The columns that the update sets start no cascade to c.
		d.run("update p set x = (select max(k) from c where c.a = p.id)").ok()
		d.same()
		for _, table := range []string{"c", "o", "q"} {
			_, err := d.i.c.Exec(t.Context(), "update p set id = (select max(a) from "+table+" where "+table+".a = p.id)")
			e, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint(err))
			is.True(t, strings.HasPrefix(e.What, "correlated subquery in SET that reads a table whose rows ON UPDATE CASCADE of the update changes, "), e.What)
			is.Equal(t, 18, e.Offset)
		}
	})

	t.Run("should name the keys that an update can break through a cascade beside SQLite's message", func(t *testing.T) {
		d := newDuo(t, 0, "create table p (id int primary key) strict, without rowid", "create table r (id int primary key) strict, without rowid",
			"create table c (id int primary key references p (id) on update cascade references r (id) references p (id) references p (id), v int, w int references r (id)) strict, without rowid",
			"create table e (id int primary key references c (id)) strict, without rowid",
			"insert into p values (1), (2)", "insert into r values (1), (2), (3)", "insert into c values (1, 1, null), (2, 2, null)", "insert into e values (2)")
		for _, c := range []struct{ src, advice string }{
			// The key of w is not among them, since the update does not set it.
			{"update c set id = 1 + id where id = 2", "a row with the values must be in the table that is referenced when the statement ends: c (id) REFERENCES p (id), c (id) REFERENCES r (id); " +
				"and before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: e (id) REFERENCES c (id)"},
			// The rows of c get the value over the key that cascades, so the other key of the same columns holds too.
			{"update p set id = 9 where id = 1", "a row with the values must be in the table that is referenced when the statement ends: c (id) REFERENCES r (id); " +
				"and before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: e (id) REFERENCES c (id)"},
			{"update p set id = 3 where id = 2", "a row with the values must be in the table that is referenced when the statement ends: c (id) REFERENCES r (id); " +
				"and before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: e (id) REFERENCES c (id)"},
			{"delete from p", "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: c (id) REFERENCES p (id)"},
		} {
			d.run(c.src).is(keyFailed)
			_, err := d.i.c.Exec(t.Context(), c.src)
			e, ok := errors.AsType[*sqlerr.Error](err)
			is.True(t, ok, c.src)
			is.Equal(t, c.advice, e.Advice)
		}
		d.run("update p set id = 3 where id = 1").ok()
		d.same()
		// The key of (b, a) holds with that of (a, b), which cascades.
		d = newDuo(t, 0, "create table p (x int, y int, primary key (x, y)) strict, without rowid", "create table r (id int primary key) strict, without rowid",
			"create table c (k int primary key, a int references r (id), b int, foreign key (a, b) references p (x, y) on update cascade, foreign key (b, a) references p (y, x)) strict, without rowid",
			"insert into p values (1, 1)", "insert into r values (1)", "insert into c values (1, 1, 1)")
		advice := func(src string) string {
			t.Helper()
			d.run(src).is(keyFailed)
			_, err := d.i.c.Exec(t.Context(), src)
			e, ok := errors.AsType[*sqlerr.Error](err)
			is.True(t, ok, src)
			return e.Advice
		}
		is.Equal(t, "a row with the values must be in the table that is referenced when the statement ends: c (a) REFERENCES r (id)", advice("update p set x = 2"))
		// The cascade of x moves the second row before it comes to it, over the other key, so the row keeps its x.
		d = newDuo(t, 0, "create table t (k int primary key, p int unique, x int references t (p) on update cascade, v int, z int, unique (x, v), foreign key (k, z) references t (x, v) on update cascade) strict, without rowid",
			"insert into t values (9, 1, null, null, null), (0, null, 1, 10, null), (1, null, 1, 20, 10)")
		moved := "a row with the values must be in the table that is referenced when the statement ends: t (x) REFERENCES t (p)"
		is.Equal(t, moved, advice("update t set p = 2 where k = 9"))
		d.run("create table e (id int primary key, r int references t (p)) strict, without rowid").ok()
		is.Equal(t, moved+"; and before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: e (r) REFERENCES t (p)", advice("update t set p = 2 where k = 9"))
		// The first child changes the row that it references again, and the second gets the value from before.
		d = newDuo(t, 0, "create table t (k int primary key, a int, b int, c int, unique (a, b), foreign key (b, c) references t (a, b) on update cascade) strict, without rowid",
			"insert into t values (1, 1, 1, 1), (2, 3, 1, 1)")
		is.Equal(t, "a row with the values must be in the table that is referenced when the statement ends: t (b, c) REFERENCES t (a, b)", advice("update t set a = 2 where k = 1"))
		// The key that leads into such a circle can be the broken one, and so can the key that leads out of it.
		d = newDuo(t, 0, "create table p (id int primary key) strict, without rowid",
			"create table t (k int primary key, x int references p (id) on update cascade, v int, z int, unique (x, v), foreign key (k, z) references t (x, v) on update cascade) strict, without rowid",
			"insert into p values (1)", "insert into t values (0, 1, 10, null), (1, 1, 20, 10)")
		is.Equal(t, "a row with the values must be in the table that is referenced when the statement ends: t (x) REFERENCES p (id)", advice("update p set id = 2"))
		d = newDuo(t, 0, "create table e (k int primary key) strict, without rowid", "create table p (k int primary key, b int unique) strict, without rowid",
			"create table d (y int primary key references p (b) on update cascade) strict, without rowid", "alter table p add column a int references d (y) on update cascade",
			"create unique index pa on p (a)", "alter table e add column f int references p (a) on update cascade",
			"insert into p values (1, 5, null), (2, 1, null)", "insert into d values (5), (1)", "update p set a = 1 where k = 1", "insert into e values (1, 1)")
		is.True(t, strings.Contains(advice("update p set a = 5, b = 3 where k = 1"), "e (f) REFERENCES p (a)"))
		// The names of the columns can make two keys read alike.
		d = newDuo(t, 0, "create table p (id int primary key) strict, without rowid",
			`create table t (k int primary key, x int references p (id) on update cascade, v int, "z, q" int, "k, z" int, q int, unique (x, v), foreign key (k, "z, q") references t (x, v) on update cascade, foreign key ("k, z", q) references t (x, v) on update cascade) strict, without rowid`,
			"insert into p values (1)", "insert into t values (0, 1, 10, null, null, null), (1, 1, 20, 10, null, null)")
		is.Equal(t, "a row with the values must be in the table that is referenced when the statement ends: t (x) REFERENCES p (id)", advice("update p set id = 2"))
		// The key of a tree cascades into itself and leads nowhere else.
		d = newDuo(t, 0, "create table t (id int primary key, parent int references t (id) on update cascade) strict, without rowid", "create table c (id int primary key references t (id)) strict, without rowid",
			"insert into t values (1, null), (2, 1)", "insert into c values (1)")
		is.Equal(t, "before the values of a row go, delete the rows that reference them, or set their columns to NULL or to those of another row: c (id) REFERENCES t (id)", advice("update t set id = 3 where id = 1"))
		// Two cascades to one table that lead nowhere else break neither of their keys.
		d = newDuo(t, 0, "create table p (id int primary key) strict, without rowid", "create table r (id int primary key) strict, without rowid",
			"create table c (a int primary key references p (id) on update cascade references r (id), b int references p (id) on update cascade) strict, without rowid",
			"insert into p values (1)", "insert into r values (1)", "insert into c values (1, 1)")
		is.Equal(t, "a row with the values must be in the table that is referenced when the statement ends: c (a) REFERENCES r (id)", advice("update p set id = 2"))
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
		// The first of the three errors that a column has, in this order.
		d.run("alter table p add column a int not null default (unixepoch()) references p (id)").is("1/1: Cannot add a column with non-constant default")
		d.run("alter table p add column a int not null default (null) references p (id)").is("1/1: Cannot add a NOT NULL column with default value NULL")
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

	t.Run("should name the first table by its name that references the columns of the index, whichever was created first", func(t *testing.T) {
		for _, names := range [][]string{{"c", "b"}, {"b", "c"}} {
			d := newDuo(t, 0, setup...)
			for _, name := range names {
				d.run("create table " + name + " (k int primary key, a int references p (u))" + tail).ok()
			}
			_, err := d.i.c.Exec(t.Context(), "drop index pu")
			e, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok)
			is.True(t, strings.HasPrefix(e.What, "DROP INDEX of the unique index of the columns that a FOREIGN KEY of b references; "), e.What)
		}
	})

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

func TestEngine_foreignKeyUpdateTables(t *testing.T) {
	const tail = " strict, without rowid"
	setup := []string{
		"create table p (id int primary key, u int unique)" + tail,
		"create table q (a int primary key)" + tail,
		"create table r (z int primary key references p (id) on update cascade, r int references r (z) on update cascade)" + tail,
		"create table r2 (z int primary key references P (U) on update cascade)" + tail,
	}
	// crossed is the refusal of two keys that give a column the values of two columns of a table.
	crossed := func(column, first, second, table string) string {
		return "ON UPDATE CASCADE of two FOREIGN KEYs that give the column " + column + " the values of " + first + " and " + second + " of the table " + table + ", where an UPDATE of both would leave one or the other by the order of the keys; " +
			"leave it out of both, and to change a value that rows reference, with an UPDATE that neither sets nor reads the referencing columns itself, in one transaction read the keys of those rows, set their columns to NULL, UPDATE the value, and set the columns to the new one, where a row that references itself may have a new key by then, " +
			"and if other rows reference those columns, do the same for them first; where they are NOT NULL and no row references another column of the row, insert a copy of the row with the new value, and with other values in any other unique column, set the columns to the new value, delete the old row, and give the new one its other unique values"
	}

	for _, c := range []struct{ src, want string }{
		// A key that says what an update does, and two that give a column the values of one column of a table, or of
		// which one alone cascades.
		{"create table c (k int primary key, a int references p (id) on update no action on delete no action)" + tail, ""},
		{"create table c (k int primary key, a int references p (id) on update cascade references r (z) on update cascade references r (z) on delete cascade)" + tail, ""},
		{"create table c (k int primary key, a int references p (id) on update cascade references p (u) on update no action)" + tail, ""},
		{"create table c (o int references p (id) on update cascade, k int, up int, by int, primary key (o, k), foreign key (o, up) references c (o, k) on update cascade, foreign key (o, by) references c (o, k) on update cascade)" + tail, ""},
	} {
		t.Run("should give SQLite's answer to "+c.src, func(t *testing.T) { pin(t, setup, c.src, c.want) })
	}

	for _, c := range []struct {
		src  string
		of   []string
		last string
	}{
		{"create table c (k int primary key, a int references p (id) on update cascade references p (u) on update cascade)" + tail, []string{"a", "id", "u", "p"}, "p (u)"},
		{"create table c (k int primary key, a int references p (id) on update cascade, foreign key (a) references p (u) on update cascade on delete cascade)" + tail, []string{"a", "id", "u", "p"}, "p (u)"},
		{"create table c (k int, a int unique, b int, primary key (k, a), foreign key (b, a) references c (k, a) on update cascade, foreign key (b) references c (a) on update cascade)" + tail, []string{"b", "k", "a", "c"}, "c (a)"},
		{"create table c (a int references c (k) on update cascade references p (id) on update cascade, k int primary key references p (u) on update cascade)" + tail, []string{"a", "u", "id", "p"}, "p (id)"},
		{"alter table q add column c int references p (u) on update cascade references p (id) on delete cascade on update cascade", []string{"c", "u", "id", "p"}, "p (id)"},
		{"create table c (k int primary key references r (z) on update cascade references r2 (z) on update cascade)" + tail, []string{"k", "id", "u", "p"}, "r2 (z)"},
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
			is.Equal(t, crossed(c.of[0], c.of[1], c.of[2], c.of[3]), e.What)
			is.Equal(t, strings.LastIndex(c.src, c.last), e.Offset)
			is.Equal(t, state, i.state())
		})
	}

	t.Run("should keep what an update does over a restart and a replay, also of a key of an added column", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		d.run("alter table q add column b int references p (id) on delete set null on update cascade").ok()
		d.run("insert into p values (1, 1)").ok()
		d.run("insert into q values (1, 1)").ok()
		for n, empty := range []bool{true, false} {
			state := d.same()
			d.i.restart(empty, engine.Options{})
			is.Equal(t, state, d.i.state())
			d.run(fmt.Sprintf("update p set id = %v", n+5)).ok()
			is.True(t, strings.Contains(d.same(), fmt.Sprintf(": 1,%v\n", n+5)))
		}
	})
}

// An update of a referenced column of a table that references itself, which sets no column that references.
func TestEngine_foreignKeySelfReference(t *testing.T) {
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
		t.Run("should fail as SQLite does for a row without its parent beside "+test.name, func(t *testing.T) {
			d := newDuo(t, 0, test.setup...)
			before := d.same()
			d.run(test.src).is(keyFailed)
			is.Equal(t, before, d.same())
		})
	}

	for _, test := range []struct{ name, rows, src string }{
		{"an update that changes no value", "(1, 1, 1, 1), (2, 2, 2, 1)", "update t set u = v"},
		{"an update of a row that no other references", "(1, 4, 1, 2), (2, 2, 2, 2)", "update t set u = v"},
		{"an upsert", "(1, 1, 1, 1), (2, 2, 2, 1)", "insert into t values (1, 1, 1, 1), (2, 2, 2, 1) on conflict (k) do update set u = v"},
	} {
		t.Run("should run as SQLite does what leaves every row its parent: "+test.name, func(t *testing.T) {
			d := newDuo(t, 0, "create table t (k int primary key, u int unique, v int, d int references t (u)"+tail, "insert into t values "+test.rows)
			d.run(test.src).ok()
			changes, _ := d.o.changes(t)
			is.Equal(t, changes, d.i.changes)
			d.same()
		})
	}

	t.Run("should fail as SQLite does for a row without its parent that an update leaves beside a cascade in a table that references itself", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table h (q int primary key"+tail,
			"create table g (x int, y int, z int references h (q), primary key (x, y)"+tail,
			"create table f (a int, b int, k int, d int, primary key (a, b), foreign key (k, d) references f (a, b), foreign key (b, a) references g (x, y) on update cascade, foreign key (k, d) references g (x, y) on update cascade"+tail,
			"insert into h values (1)", "insert into g values (1, 1, 1)", "insert into f values (1, 1, 1, 1)")
		before := d.same()
		d.run("update g set x = 11, y = 11, z = 9").is(keyFailed)
		is.Equal(t, before, d.same())
	})

	t.Run("should run as SQLite does a cascade into a table that references itself, after which every row has its parent", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table p (id int primary key"+tail,
			"create table t (k int primary key, id int unique references p (id) on update cascade, q int references t (id)"+tail,
			"insert into p values (1), (2), (3), (5)", "insert into t values (0, 1, 1), (1, 2, 1)")
		d.run("update p set id = id - 1").ok()
		d.same()
	})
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
			if err := i.c.Commit(t.Context()); err != nil && planted {
				return err.Error()
			} else {
				is.NotError(t, err)
			}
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
			if planted {
				// The log can be one that no instance can replay.
				d, err := core.Open(t.Context(), i.host, i.store.Client(fmt.Sprint("replay", path == ""), nil), filepath.Join(t.TempDir(), "replay.db"), "db", coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: time.Hour, Logger: i.coreLog}))
				is.NotError(t, err)
				broken := d.Wait(t.Context())
				_ = d.Close(t.Context())
				if broken != nil {
					i.path = last
					i.open(false, options)
					return fmt.Sprintf("after a replay, %v", broken)
				}
			}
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
			for _, profile := range []*stmttest.Profile{stmttest.ForeignKeys, stmttest.KeyUpdates} {
				seed := profile.Seed(3_000_000 + k)
				t.Run(fmt.Sprint(seed), func(t *testing.T) {
					t.Parallel()
					is.Equal(t, "", foreignReplay(t, seed, ""))
				})
			}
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
		const want = "[0] false, [1] false, [3] false, [2] true, [1 2] true"
		is.Equal(t, want, constraints(i.d))
		i.restart(true, engine.Options{})
		is.Equal(t, want, constraints(i.d))
	})

	for _, bug := range []struct {
		profile *stmttest.Profile
		engine  string
		core    []string
		finds   string
	}{
		{stmttest.ForeignKeys, "foreignActionsLost", []string{"cacheActs"}, "after a replay, "},
		{stmttest.ForeignKeys, "", []string{"keysForgotten"}, "after a replay, "},
		{stmttest.KeyUpdates, "updateLost", []string{"cacheActs"}, "after a replay, "},
	} {
		t.Run(fmt.Sprint("should find the planted bugs ", bug.engine, " ", bug.core), func(t *testing.T) {
			found := 0
			for k := range uint64(20) {
				if failure := foreignReplay(t, bug.profile.Seed(3_000_000+k), bug.engine, bug.core...); strings.Contains(failure, bug.finds) {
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

func TestEngine_foreignKeyCascadeEvent(t *testing.T) {
	t.Run("should log the rows that the cascades of an update changed, for a statement that sets a column that a key with a cascade references", func(t *testing.T) {
		h := &events{}
		options := forward()
		options.Logger = slog.New(h)
		i := newInstance(t, options)
		for _, s := range cascadeTables {
			is.Equal(t, "", i.exec(s).err, s)
		}
		const none = "<none>"
		for _, c := range []struct{ src, rows, cascaded, code string }{
			{"update p set id = 9 where id = 1", "1", "7", none},
			{"update p set id = 9 where id = 1", "0", "0", none},
			{"update p set id = id", "6", "0", none},
			{"update p set id = id + 10", "0", "0", "787"},
			{"update p set u = u + 1000 where id < 3 returning id", "1", "2", none},
			{"insert into p values (8, 1, 'z', 1200) on conflict (u) do update set id = 7, x = 0", "1", "3", none},
			{"insert into p values (8, 1, 'z', 8) on conflict (u) do update set id = 7, x = 0", "1", "0", none},
			{"insert into p values (8, 1, 'z', 8) on conflict (u) do nothing", "0", none, none},
			{"update c set a = 7", "3", none, none},
			{"delete from o where a = 7", "1", none, none},
		} {
			_, _ = i.c.Exec(t.Context(), c.src)
			e, _ := h.last(t)
			var got []string
			for _, name := range []string{"statement.rows", "statement.update.cascaded", "sqlite.extended_code"} {
				v, ok := e[name]
				if !ok {
					v = none
				}
				got = append(got, v)
			}
			is.EqualSlice(t, []string{c.rows, c.cascaded, c.code}, got, c.src)
		}
	})
}

func TestEngine_foreignKeyOrder(t *testing.T) {
	const strict = ") strict, without rowid"
	const parent = "create table p (id int primary key, u int unique, unique (u, id)" + strict
	const child = " (k int primary key, u int not null references p (u) on update cascade" + strict
	tests := []struct {
		name string
		// setUp are statements that both run, of which each element is a transaction.
		setUp []string
		src   string
		want  string
	}{
		{name: "should cascade first to the table that was created last", src: "update p set u = null", want: "19/1299: NOT NULL constraint failed: b.u",
			setUp: []string{parent, "create table a" + child, "create table b" + child, "insert into p values (1, 1); insert into a values (1, 1); insert into b values (1, 1)"}},
		{name: "should cascade first to the table that was created last, also where its name comes first", src: "update p set u = null", want: "19/1299: NOT NULL constraint failed: a.u",
			setUp: []string{parent, "create table b" + child, "create table a" + child, "insert into p values (1, 1); insert into a values (1, 1); insert into b values (1, 1)"}},
		{name: "should cascade first to a table that was dropped and created again in the transaction that created the other", src: "update p set u = null", want: "19/1299: NOT NULL constraint failed: a.u",
			setUp: []string{parent, "create table a" + child, "drop table a; create table b" + child + "; create table a" + child, "insert into p values (1, 1); insert into a values (1, 1); insert into b values (1, 1)"}},
		{name: "should cascade first to a table that was created twice in the transaction that created the other", src: "update p set u = null", want: "19/1299: NOT NULL constraint failed: a.u",
			setUp: []string{parent, "create table a" + child + "; create table b" + child + "; drop table a; create table a" + child, "insert into p values (1, 1); insert into a values (1, 1); insert into b values (1, 1)"}},
		{name: "should cascade first to the table that was created last, also where a rename gave it the name that comes first and the parent and the column another", src: "update q set w = null", want: "19/1299: NOT NULL constraint failed: 0.u",
			setUp: []string{parent, "create table a" + child, "create table b" + child, "insert into p values (1, 1); insert into a values (1, 1); insert into b values (1, 1)",
				`alter table p rename to q; alter table q rename column u to w; alter table b rename to "0"`}},
		{name: "should cascade first to a table that was created after another in the transaction that gave that one its name", src: "update p set u = null", want: "19/1299: NOT NULL constraint failed: a.u",
			setUp: []string{parent, "create table a" + child, "alter table a rename to b; create table a" + child, "insert into p values (1, 1); insert into a values (1, 1); insert into b values (1, 1)"}},
		{name: "should take the constraint of the table that is declared last first, one of one column", src: "update p set id = 2, u = null",
			setUp: []string{parent, "create table c (k int primary key, a int, b int, foreign key (a, b) references p (u, id) on update cascade, foreign key (a) references p (u) on update cascade" + strict,
				"insert into p values (1, 1); insert into c values (1, 1, 1)"}},
		{name: "should take the constraint of the table that is declared last first, one of two columns", src: "update p set id = 2, u = null",
			setUp: []string{parent, "create table c (k int primary key, a int, b int, foreign key (a) references p (u) on update cascade, foreign key (a, b) references p (u, id) on update cascade" + strict,
				"insert into p values (1, 1); insert into c values (1, 1, 1)"}},
		{name: "should take the key of a column after the constraints of the table", src: "update p set id = 2, u = null",
			setUp: []string{parent, "create table c (k int primary key, a int references p (u) on update cascade, b int, foreign key (a, b) references p (u, id) on update cascade" + strict,
				"insert into p values (1, 1); insert into c values (1, 1, 1)"}},
		{name: "should take the key of an added column after the constraints of the table, and before those of the other columns", src: "update p set id = 2, u = null",
			setUp: []string{parent, "create table c (k int primary key, a int references p (id) on update cascade, b int, unique (a, b), foreign key (b) references p (id) on update cascade" + strict,
				"alter table c add column d int references p (u) on update cascade", "create unique index c_ad on c (a, d)", "create unique index c_bd on c (b, d)",
				"create table l (k int primary key, x int, y int, foreign key (x, y) references c (a, d) on update cascade" + strict, "create table m (k int primary key, x int, y int, foreign key (x, y) references c (b, d) on update cascade" + strict,
				"insert into p values (1, 1); insert into c values (1, 1, 1, 1); insert into l values (1, 1, 1); insert into m values (1, 1, 1)"}},
		{name: "should not change a row again that lost its reference to a NULL, further down a chain", src: "update p set id = 2, u = null",
			setUp: []string{parent, "create table middle (k int primary key, a int, b int, unique (a, b), foreign key (b) references p (id) on update cascade, foreign key (a) references p (u) on update cascade" + strict,
				"create table leaf (k int primary key, x int, y int, foreign key (x, y) references middle (a, b) on update cascade" + strict, "insert into p values (1, 1); insert into middle values (1, 1, 1); insert into leaf values (1, 1, 1)"}},
		{name: "should delete by the key that is declared last first, which cuts a chain that is too long", src: "delete from t where k = 1",
			setUp: []string{"create table t (k int primary key, a int, b int, foreign key (a) references t (k) on delete cascade, foreign key (b) references t (k) on delete cascade" + strict, deepChain(1001)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// The order is the same where the cache is made from the log, and where it is made from a snapshot.
			for _, cache := range []string{"written", "replayed", "loaded"} {
				d := newDuo(t, 0)
				for _, texts := range test.setUp {
					is.NotError(t, d.i.c.Begin(t.Context()))
					is.Equal(t, "", d.o.run(t, "begin").err)
					for _, src := range strings.Split(texts, "; ") {
						d.run(src).ok()
					}
					is.NotError(t, d.i.c.Commit(t.Context()))
					is.Equal(t, "", d.o.run(t, "commit").err)
				}
				if cache != "written" {
					s := newSnapshots(4)
					name, err := s.write(t.Context(), d.i.d, cache)
					is.NotError(t, err)
					d.i.close()
					d.i.newCache()
					if cache == "loaded" {
						is.Equal(t, "", s.load(t.Context(), d.i.path, d.i.coreOptions(), name, 0))
					}
					d.i.open(false, engine.Options{})
				}
				d.run(test.src).is(test.want)
				d.same()
			}
		})
	}
}

// deepChain is an insert into the table t (k, a, b) of n rows, each of which references the one before by a, and
// the last also the first by b.
func deepChain(n int) string {
	rows := make([]string, n)
	for i := range rows {
		rows[i] = fmt.Sprintf("(%d, %v, null)", i+1, map[bool]any{true: "null", false: i}[i == 0])
	}
	rows[n-1] = fmt.Sprintf("(%d, %d, 1)", n, n-1)
	return "insert into t values " + strings.Join(rows, ", ")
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
		{"rebuild a table that references itself", "alter table t alter column up drop not null", "ALTER TABLE ALTER COLUMN DROP NOT NULL; ", []string{"create table t (k int primary key, up int not null references t (k)" + tail, "insert into t values (1, 2), (2, 2)"}, nil,
			[]string{"create table t2 (k int primary key, up int not null" + tail, "insert into t2 select * from t", "drop table t", "create table t (k int primary key, up int references t (k)" + tail, "insert into t select * from t2", "drop table t2"}},
		{"replace of a row that others reference", "insert or replace into p values (1, 11)", "INSERT OR REPLACE; ", []string{parent, rows, child("on delete cascade"), children, "create table s (k int primary key, a int references p (id) on delete set null" + tail, "insert into s values (1, 1), (2, 2)"}, nil,
			[]string{"delete from c where a = 1", "update s set a = null where a = 1", "insert into p values (1, 11) on conflict (id) do update set u = excluded.u"}},
		{"a key that replaces a row that others reference", "create table p (id int, u int, primary key (id) on conflict replace" + tail, "ON CONFLICT REPLACE in a PRIMARY KEY; ", nil,
			[]string{rows, child("on delete cascade"), children, "insert into p values (1, 11)"},
			[]string{"create table p (id int primary key, u int" + tail, rows, child("on delete cascade"), children, "delete from c where a = 1", "insert into p values (1, 11) on conflict (id) do update set u = excluded.u"}},
		{"on update restrict", child("on update restrict"), "ON UPDATE RESTRICT; ", []string{parent, rows},
			[]string{children, "update p set id = 9 where id = 1", "update p set id = 9 where id = 3"},
			[]string{child(""), children, "-update p set id = 9 where id = 1", "update p set id = 9 where id = 3"}},
		{"two cascades of an update that give one column two values", "create table c (k int primary key, a int, b int, foreign key (a, b) references q (x, y) on update cascade, foreign key (b, a) references q (x, y) on update cascade" + tail, "ON UPDATE CASCADE of two FOREIGN KEYs that give the column b the values of y and x of the table q, ",
			[]string{"create table q (x int, y int, v int unique, primary key (x, y)" + tail, "insert into q values (1, 1, 1), (4, 3, 2)"},
			[]string{"insert into c values (1, 1, 1)", "update q set x = 3, y = 4 where x = 1"},
			[]string{"create table c (k int primary key, a int, b int, foreign key (a, b) references q (x, y), foreign key (b, a) references q (x, y)" + tail, "insert into c values (1, 1, 1)", "-update q set x = 3, y = 4 where x = 1",
				"update c set a = null, b = null where k = 1", "update q set x = 3, y = 4 where x = 1", "update c set a = 4, b = 3 where k = 1"}},
		{"two cascades of an update over columns that are not null", "create table c (k int primary key, a int not null references p (id) on update cascade references p (u) on update cascade" + tail, "ON UPDATE CASCADE of two FOREIGN KEYs that give the column a the values of id and u of the table p, ",
			[]string{parent, "insert into p values (1, 1), (3, 4), (5, 5)"},
			[]string{"insert into c values (1, 1), (2, 1), (3, 5)", "update p set id = 7, u = 7 where id = 1"},
			[]string{"create table c (k int primary key, a int not null references p (id) references p (u)" + tail, "insert into c values (1, 1), (2, 1), (3, 5)",
				"insert into p values (7, 7)", "update c set a = 7 where a = 1", "delete from p where id = 1"}},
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
		{"rebuild a parent", "alter table p alter column u set not null", "ALTER TABLE ALTER COLUMN SET NOT NULL; ", []string{parent, child(""), "create unique index ca on c (a, k)", "create table g (k int primary key, c int references c (k)" + tail, rows, children, "insert into g values (1, 4), (2, null)"}, nil,
			[]string{"create table g2 (k int primary key, c int" + tail, "insert into g2 select * from g", "drop table g", "create table c2 (k int primary key, a int default 3" + tail, "insert into c2 select * from c", "drop table c", "create table p2 (id int primary key, u int unique" + tail, "insert into p2 select * from p", "drop table p", "create table p (id int primary key, u int not null unique" + tail, "insert into p select * from p2", "drop table p2", child(""), "insert into c select * from c2", "drop table c2", "create unique index ca on c (a, k)", "create table g (k int primary key, c int references c (k)" + tail, "insert into g select * from g2", "drop table g2"}},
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

// runKeyed is [oracle.run] of a write of the profile of foreign keys. It fails if SQLite takes a write that
// leaves a row without its parent, which `pragma foreign_key_check` finds.
func (o *oracle) runKeyed(t testing.TB, src string, args ...any) answer {
	t.Helper()
	want := o.run(t, src, args...)
	if want.err == "" {
		changes, _ := o.changes(t)
		broken := o.runAsWritten(t, "pragma foreign_key_check")
		is.Equal(t, "", broken.err)
		is.Equal(t, 0, len(broken.rows), "SQLite takes a write that leaves a row without its parent: "+src)
		o.setChanges(t, changes)
	}
	return want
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
		keys = stmttest.AddKeyColumn(keys, s.ColumnText(0), s.ColumnText(1), int(s.ColumnInt64(2)), int(s.ColumnInt64(3)), int(s.ColumnInt64(4)), s.ColumnText(5), s.ColumnText(6))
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
	// rule and refusal are what refuses the statement, as [stmttest.KeyRefusal] says, and then it does not run.
	rule, refusal string
	// kind names what a write does with the foreign keys, and how it ends, or is "".
	kind string
	// acts reports whether the statement is a delete from a table that a key with an action references, and
	// cascaded and nulled are the rows that the actions deleted, and set to NULL.
	acts             bool
	cascaded, nulled int64
	// updates reports whether the statement is an update or an upsert that sets a column which a key that
	// cascades references, updated are the rows that the cascades changed, and cascades names what they can do.
	updates  bool
	updated  int64
	cascades []string
	// moved is the refusal that s4ql can have for an update that fails in SQLite, and whose cascades can give another
	// primary key to a row that it found, or "".
	moved string
	// before is SQLite's count of changes before the statement.
	before int64
	// recounted is set where SQLite counts the rows of a table that it drops.
	recounted bool
}

// recounting is the excuse of a DROP TABLE of a table that references itself, whose rows changes() has in SQLite.
const recounting = "foreign keys: DROP TABLE of a table that references itself, after which SQLite counts its rows"

// movesFound is a part of the message that refuses an update for whose row a cascade gives another primary key to
// a row that the update found and has yet to change.
const movesFound = "changes the primary key of another before the UPDATE comes to it"

// keyed runs the statement s, or nil, of the text src on SQLite, unless s4ql refuses it by its rules. SQLite's
// count of changes is then what s4ql gives.
func (o *oracle) keyed(t testing.TB, s stmt.Statement, src string, args []any, readOnly bool) keyedRun {
	t.Helper()
	k := keyedRun{}
	k.before, _ = o.changes(t)
	switch s.(type) {
	case *stmt.DropTable, *stmt.DropIndex:
		// A read-only transaction refuses them for that before it looks for the keys.
		if readOnly {
			break
		}
		k.rule, k.refusal = stmttest.KeyRefusal(s, keyed{t, o})
	default:
		k.rule, k.refusal = stmttest.KeyRefusal(s, keyed{t, o})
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
	found := int64(-1)
	if u, ok := s.(*stmt.Update); ok {
		var moves bool
		if k.cascades, moves = stmttest.CascadeKinds(u.Set, name, columns, keys, func(table string) []int {
			_, columns := o.columns(t, table)
			return stmttest.KeyOf(columns)
		}); moves {
			q, bound := stmttest.SelectText(&stmt.Select{Table: u.Table, Where: u.Where, Subqueries: u.Subqueries}, args, "")
			if a := o.runAsWritten(t, q, bound...); a.err == "" {
				found = int64(len(a.rows))
			}
		}
	}
	is.Equal(t, "", o.run(t, "savepoint s4ql_moves").err)
	k.want = o.runKeyed(t, src, args...)
	changes, _ := o.changes(t)
	if found >= 0 && k.want.err == "" && changes < found {
		// SQLite left out a row whose key a cascade had changed.
		is.Equal(t, "", o.run(t, "rollback to s4ql_moves").err)
		is.Equal(t, "", o.run(t, "release s4ql_moves").err)
		o.setChanges(t, k.before)
		return keyedRun{rule: movesFound, refusal: stmttest.MovesFound(name), before: k.before}
	}
	is.Equal(t, "", o.run(t, "release s4ql_moves").err)
	o.setChanges(t, changes)
	if found >= 0 && k.want.err != "" {
		k.moved = stmttest.MovesFound(name)
	}
	if _, ok := s.(*stmt.Delete); ok {
		k.acts = slices.ContainsFunc(keys, func(key stmttest.TableKey) bool {
			return strings.EqualFold(key.Parent, name) && key.OnDelete != stmt.NoAction
		})
		if k.want.err == "" {
			k.cascaded = rows - o.rowCount(t) - changes
			k.nulled = o.totalChanges(t) - total - changes - k.cascaded
		}
	}
	switch s := s.(type) {
	case *stmt.Update:
		k.updates = stmttest.CascadesUpdate(s.Set, name, columns, keys)
	case *stmt.Insert:
		k.updates = s.Conflict.Action == stmt.DoUpdate && stmttest.CascadesUpdate(s.Conflict.Set, name, columns, keys)
	}
	if k.updates && k.want.err == "" {
		k.updated = o.totalChanges(t) - total - changes
	}
	if k.updated == 0 {
		k.cascades = nil
	}
	for i := range k.cascades {
		k.cascades[i] = "cascade " + k.cascades[i]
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
	case k.updated > 0:
		k.kind += " whose cascades change rows"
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

func TestPair_fuzzKeyed(t *testing.T) {
	t.Run("should compare a write of a table with a foreign key that reads the clock or draws random bytes", func(t *testing.T) {
		p := newPair(t, newInstance(t, generatedOptions()), tally{})
		p.fuzzed = true
		for _, src := range []string{
			"create table p (k int primary key, at text, b blob) strict, without rowid",
			"create table c (k int primary key, a int references p (k), at text, b blob) strict, without rowid",
			"insert into p values (1, strftime('%s'), randomblob(4))",
			"insert into c values (1, 1, strftime('%Y-%m-%dT%H:%M:%fZ'), randomblob(4)), (2, null, null, randomblob(2))",
			"insert into c values (3, 9, strftime('%s'), randomblob(4))",
			"update c set at = strftime('%H:%M'), b = randomblob(8)",
			"update p set b = randomblob(3) returning b",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: strings.Contains(src, "returning"), Supported: true}), src)
		}
		is.Equal(t, p.o.state(t), p.i.state())
	})
}

// fuzzKeyed is [pair.checkKeyed] for a call c of [FuzzSQL], and reports whether it held it: a statement that
// declares a foreign key, that changes the rows or the schema of a table with one, or that drops an index. It
// leaves to the other checks a statement that the engine refuses for its types or that fails with an error of
// evaluation, which the keys do not decide, and one that inserts the rows of a select that can give more than one,
// whose order can decide.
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
	if kind, _ := checkArguments(c, answer{}); kind != "" {
		return "", false
	}
	if rule, _ := stmttest.KeyRefusal(s, keyed{t, p.o}); rule == "" {
		is.NotError(t, p.i.c.Begin(t.Context()))
		got := p.i.queryValues(c.Src, values(c.Args))
		is.NotError(t, p.i.c.Rollback(t.Context()))
		if got.err == "not supported" && !strings.Contains(got.message, movesFound) || got.err == evaluationError {
			return "", false
		}
	}
	if insertsSelect(s) && p.o.prepare(t, c.Src) == nil && !p.readOnly {
		plan, err := selectedPlan(t, p.o, c.Src, s.(*stmt.Insert), oracleArgs(c.Args), 0, nil, nil)
		if errors.Is(err, stmttest.ErrSelectNotHeld) || errors.Is(err, stmttest.ErrNotHeld) || err == nil && slices.ContainsFunc(plan.Outcomes, func(o stmttest.SelectedOutcome) bool { return len(o.Rows) > 1 }) {
			return "", false
		}
		if err != nil {
			return fmt.Sprintf("%q: the model of the insert: %v", c.Src, err), true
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

// keyPrefix is the start of the kinds of what the pair counts of the foreign keys.
func (p *pair) keyPrefix() string {
	switch {
	case p.drops:
		return stmttest.DropColumns.KeyKind()
	case p.foreigns && p.renames:
		return stmttest.AlterRename.KeyKind()
	case p.foreigns && p.advice == stmttest.KeyUpdates.KeyKind():
		return p.advice
	}
	return stmttest.ForeignKeys.KeyKind()
}

// checkKeyed runs the call c of a profile of foreign keys, which is no select, on both instances of the pair
// and in SQLite, and compares what each gives: the rows of a RETURNING, the error with its offset, the count of
// changes, and the rows that the event says the actions of a delete, or the cascades of an update, changed. A statement on the schema that the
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
			count = func(kind string) { p.count(p.keyPrefix() + kind) }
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
			if got.err != "not supported" || !stmttest.SameRefusal(got.message, k.refusal) {
				return fail("the engine gives %v (%q), and s4ql refuses it with %q", got, got.message, k.refusal)
			}
			count("refused: " + k.rule)
			continue
		}
		if k.moved != "" && stmttest.SameRefusal(got.message, k.moved) {
			count("refused where SQLite fails: " + movesFound)
			p.o.setChanges(t, k.before)
			continue
		}
		want := k.want
		if !c.Query {
			want.columns, want.rows = "", nil
		}
		if got.String() != want.String() || got.offset != want.offset {
			return fail("the engine gives\n%v (%q at %v)\nand SQLite\n%v (at %v)", got, got.message, got.offset, want, want.offset)
		}
		if stmttest.ReturningOf(s).Present() {
			if failure := returnedAs(got, want); failure != "" {
				return fail("%v", failure)
			}
		}
		if changes, _ := p.o.changes(t); i.changes != changes {
			return fail("the engine counts %v changes, and SQLite %v", i.changes, changes)
		}
		if k.kind != "" {
			count(k.kind)
		}
		for _, kind := range k.cascades {
			count(kind)
		}
		if c.Follows != "" && got.err == "" {
			count("advice followed: " + c.Follows)
		}
		if i.events != nil && got.err == "" {
			if event == nil {
				return fail("the engine gives no event")
			}
			deleted, acts := event["statement.delete.cascaded"]
			nulled, err := strconv.ParseInt(event["statement.delete.nulled"], 10, 64)
			// A row that one action deletes and another sets to NULL is set to NULL only if that action comes first,
			// in the order of the rows of one key, which is another than SQLite's by an index with more columns. Each
			// key that sets to NULL can do so once, if its table has a key that deletes too.
			nulling := int64(0)
			keys := keyed{t, p.o}.Keys()
			for _, key := range keys {
				if key.OnDelete == stmt.SetNull && slices.ContainsFunc(keys, func(o stmttest.TableKey) bool { return o.Child == key.Child && o.OnDelete == stmt.Cascade }) {
					nulling++
				}
			}
			off := nulled - k.nulled
			if acts != k.acts || acts && (err != nil || deleted != fmt.Sprint(k.cascaded) || max(off, -off) > k.cascaded*nulling) {
				return fail("the event says that the actions deleted %q rows and set %q to NULL, and SQLite %v and %v", deleted, event["statement.delete.nulled"], k.cascaded, k.nulled)
			}
			if updated, updates := event["statement.update.cascaded"]; updates != k.updates || updates && updated != fmt.Sprint(k.updated) {
				return fail("the event says that the cascades changed %q rows, and SQLite %v", updated, k.updated)
			}
		}
	}
	switch {
	case c.Refusal != "" || k.rule != "":
		p.y.excused("a statement that s4ql refuses for a foreign key, checked against its rule")
		return ""
	case k.recounted:
		p.y.excused(recounting)
	}
	p.y.compared()
	p.prev, _ = p.o.changes(t)
	return ""
}
