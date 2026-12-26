package engine_test

import (
	"errors"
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

// addSetup is the database of the tests of ALTER TABLE ADD COLUMN: the table t, with an index and
// rows, and the table e, without rows.
var addSetup = []string{
	"create table t (k int primary key, a int not null, b text) strict, without rowid", "create index i on t (a desc)",
	"insert into t values (1, 10, 'x'), (2, 20, null), (3, 10, 'z')",
	"create table e (k int primary key, a int) strict, without rowid",
}

func TestEngine_addColumn(t *testing.T) {
	t.Run("should add a column of every type and default after the last one, which the older rows hold the default in, as a table that was created with it does", func(t *testing.T) {
		columns := []struct{ add, value string }{
			{"n int", "null"}, {"i int default -7", "-7"}, {"g integer not null default 9223372036854775807", "9223372036854775807"},
			{"m integer default -9223372036854775808", "-9223372036854775808"}, {"r real default .5", "0.5"}, {"z real not null default -0.0", "0.0"},
			{"s text default 'it''s'", "'it''s'"}, {"u text not null default ''", "''"}, {"x blob default x'aBcD'", "x'abcd'"}, {"y blob not null default x''", "x''"},
			{"w text default null", "null"}, {`"a ""b"" ☃" int not null default 0`, "0"}, {"rowid int default 5", "5"}, {"A1 int default (3)", "3"},
		}
		twin := "create table twin (k int primary key, a int not null, b text"
		var values []string
		for _, c := range columns {
			twin += ", " + c.add
			values = append(values, c.value)
		}
		rest := strings.Join(values, ", ")
		d := newDuo(t, 0, append(addSetup, twin+") strict, without rowid",
			"insert into twin values (1, 10, 'x', "+rest+"), (2, 20, null, "+rest+"), (3, 10, 'z', "+rest+")")...)

		for i, c := range columns {
			d.run("alter table " + []string{"t add column ", "T add ", `"t" ADD COLUMN `}[i%3] + c.add + []string{"", ";", " ; -- end"}[i%3]).ok()
			d.same()
		}
		check := func() {
			t.Helper()
			d.same()
			for _, query := range []string{
				"select * from %v", "select k, s, n from %v where a = 10", "select * from %v where i = -7 and z = 0.0 and w is null", "select * from %v order by s, k desc",
				"select count(n), count(g), sum(i) from %v", "select k from %v where s <> 'it''s'", "select a, max(g) from %v group by a",
				"select x.k, x.m, y.k, y.s from %[1]v x left join %[1]v y on y.k = x.i + 9 order by x.k", "select k from %[1]v where i = (select min(i) from %[1]v) order by k desc limit 2",
			} {
				added, created := d.run(fmt.Sprintf(query, "t")).got, d.run(fmt.Sprintf(query, "twin")).got
				is.Equal(t, created.String(), added.String(), query)
			}
		}
		check()
		// Older rows and new ones, with and without a list of columns, and by an update of each.
		for _, table := range []string{"t", "twin"} {
			d.run("insert into " + table + " values (4, 40, 'q', 1, 2, 3, 4, 5.5, 6.5, 'seven', 'eight', x'09', x'0a', 'eleven', 12, 13, 14)").ok()
			d.run("insert into " + table + " (a, k) values (50, 5)").ok()
			d.run("update " + table + " set i = i + 1, s = s || '!' where k < 5 and k > 1").ok()
			d.run("delete from " + table + " where k = 3").ok()
			d.run("insert into " + table + " (k, a, n) values (1, 0, 9) on conflict (k) do update set n = excluded.n, x = null returning k, n, x, g").ok()
		}
		check()
		d.i.restart(false, engine.Options{})
		check()
		d.i.restart(true, engine.Options{})
		check()
	})

	t.Run("should give SQLite's errors in SQLite's order, those of the rows only for a table with a row", func(t *testing.T) {
		const (
			notNull     = "1/1: Cannot add a NOT NULL column with default value NULL"
			notConstant = "1/1: Cannot add a column with non-constant default"
		)
		for _, c := range []struct{ add, always, rows string }{
			{add: "A int", always: "1/1: duplicate column name: A"},
			{add: `"K" int default (q)`, always: "1/1: duplicate column name: K"},
			{add: "a int primary key", always: "1/1: duplicate column name: a"},
			{add: "c int default (q)", always: "1/1: default value of column [c] is not constant"},
			{add: "c int default (a) primary key", always: "1/1: default value of column [c] is not constant"},
			{add: "c int primary key", always: "1/1: Cannot add a PRIMARY KEY column"},
			{add: "c int primary key not null default 1", always: "1/1: Cannot add a PRIMARY KEY column"},
			{add: "c int not null", rows: notNull},
			{add: "c int not null default null", rows: notNull},
			{add: "c int not null default (null)", rows: notNull},
			{add: "c int default (1 + 2)", rows: notConstant},
			{add: "c int not null default (1 + 2)", rows: notConstant},
			{add: "c text default current_timestamp", rows: notConstant},
			{add: "c text not null default current_date", rows: notConstant},
			{add: "c text default (current_time)", rows: notConstant},
			{add: "c text default (strftime('%Y-%m-%dT%H:%M:%fZ'))", rows: notConstant},
			{add: "c text default (lower(hex(randomblob(16))))", rows: notConstant},
			{add: "c text default ('a' || 'b')", rows: notConstant},
			{add: "c int default (coalesce(null, 1))", rows: notConstant},
			{add: "c int default (1)"},
			{add: "c int not null default 1"},
			{add: "c int default (null)"},
		} {
			d := newDuo(t, 0, addSetup...)
			d.run("alter table nosuch add " + c.add).is("1/1: no such table: nosuch")
			// Under a read-only transaction, before the rows are read.
			is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
			d.run("select 1").ok()
			for _, s := range oracleBegin(true) {
				is.Equal(t, "", d.o.run(t, s).err)
			}
			for _, table := range []string{"t", "e"} {
				want := c.always
				if want == "" {
					want = "8/8: attempt to write a readonly database"
				}
				d.run("alter table " + table + " add " + c.add).is(want)
			}
			is.NotError(t, d.i.c.Rollback(t.Context()))
			for _, s := range oracleEnd(true, false) {
				is.Equal(t, "", d.o.run(t, s).err)
			}
			d.run("alter table t add column " + c.add).is(c.always + c.rows)
			d.run("alter table e add column " + c.add).is(c.always)
			d.same()
			for _, empty := range []bool{false, true} {
				d.i.restart(empty, engine.Options{})
				d.same()
			}
		}
	})

	t.Run("should refuse a default of CAST on a table with rows, take the literal that the refusal says to write, and take it on a table without rows", func(t *testing.T) {
		for _, c := range []struct{ typ, value, literal string }{
			{"int", "cast('12' as int)", "12"},
			{"int", "-cast('3' as integer)", "-3"},
			{"text", "cast(cast(1.9 as int) as text)", "'1'"},
			{"text", "cast(x'41' as text)", "'A'"},
			{"int", "cast(null as int)", "null"},
			{"blob not null", "cast('ab' as blob)", "x'6162'"},
		} {
			d := newDuo(t, 0, addSetup...)
			src := "alter table t add c " + c.typ + " default (" + c.value + ")"
			got := d.i.exec(src)
			is.Equal(t, "not supported", got.err, src)
			is.Equal(t, "s4ql: not supported: the column c, whose default is a CAST, on the table t, which has rows; write the value that the default gives as a literal", got.message)
			// SQLite computes the same value from the literal.
			is.Equal(t, "", d.o.run(t, "savepoint cast").err)
			is.Equal(t, "", d.o.run(t, src).err)
			want := d.o.run(t, "select c from t order by k").String()
			is.Equal(t, "", d.o.run(t, "rollback to cast").err)
			is.Equal(t, "", d.o.run(t, "release cast").err)
			d.run("alter table t add c " + c.typ + " default " + c.literal).ok()
			is.Equal(t, want, d.i.query("select c from t order by k").String())
			d.run("alter table e add c " + c.typ + " default (" + c.value + ")").ok()
			d.run("insert into e (k) values (1)").ok()
			d.same()
			d.i.restart(true, engine.Options{})
			d.same()
		}
		// SQLite computes no other expression, also under a CAST.
		d := newDuo(t, 0, addSetup...)
		for _, value := range []string{"cast(1 + 1 as int)", "cast(length('a') as int)", "abs(-1)", "max(1, 2)"} {
			d.run("alter table t add c int default (" + value + ")").is("1/1: Cannot add a column with non-constant default")
		}
	})

	t.Run("should refuse the 2,001st column with SQLite's error, before the name", func(t *testing.T) {
		var columns []string
		for i := range 1999 {
			columns = append(columns, fmt.Sprint("c", i, " int"))
		}
		d := newDuo(t, 0, "create table T (k int primary key, "+strings.Join(columns[:1998], ", ")+") strict, without rowid", "insert into t (k) values (1)")
		d.run("alter table t add c1998 int default 4").ok()
		for _, add := range []string{"d int", "k int", "d int primary key", "d int not null"} {
			d.run("alter table t add " + add).is("1/1: too many columns on sqlite_altertab_T")
		}
		d.same()
	})

	t.Run("should hold NOT NULL and compute the default for the rows that are written after a column was added", func(t *testing.T) {
		d := newDuo(t, 0, addSetup...)
		d.run("alter table t add c int not null default 5").ok()
		d.run("alter table e add c int not null").ok()
		d.run("alter table e add d int default (1 + 2)").ok()

		d.run("insert into t (k, a, c) values (4, 1, null)").is("19/1299: NOT NULL constraint failed: t.c")
		d.run("update t set c = null where k = 1").is("19/1299: NOT NULL constraint failed: t.c")
		d.run("insert into e (k) values (1)").is("19/1299: NOT NULL constraint failed: e.c")
		d.run("insert into e (k, c) values (1, 2), (2, 3)").ok()
		d.run("insert into e values (3, 4)").is("1/1: table e has 4 columns but 2 values were supplied")
		d.run("select * from e").ok()
		d.same()
		d.i.restart(true, engine.Options{})
		d.same()
		d.run("insert into e (k) values (9)").is("19/1299: NOT NULL constraint failed: e.c")
	})

	t.Run("should compute the default that reads the clock or draws for each row of a table that was empty, and keep what it gave at replay", func(t *testing.T) {
		d := newDuo(t, 0, addSetup...)
		for _, add := range []string{"at text not null default current_timestamp", "id text not null default (lower(hex(randomblob(8))))"} {
			is.Equal(t, "", d.i.exec("alter table e add column "+add).err)
		}
		d.i.random.count()
		is.Equal(t, "", d.i.exec("insert into e (k) values (1), (2)").err)
		before := d.i.state()
		rows := d.i.query("select at, id from e")
		is.Equal(t, 2, len(rows.rows))
		is.True(t, rows.rows[0] != rows.rows[1])

		d.i.restart(true, engine.Options{})
		is.Equal(t, before, d.i.state())
	})

	t.Run("should add columns in a transaction, before and after writes, and undo them with its roll back", func(t *testing.T) {
		for _, commit := range []bool{false, true} {
			p := newIndexPair(t, 0, addSetup...)
			p.begin(false)
			for _, c := range []struct{ src, want string }{
				{"insert into t values (4, 40, 'q')", ""},
				{"update t set b = 'changed' where k = 1", ""},
				{"alter table t add c text not null default 'c'", ""},
				{"alter table t add c int", "1/1: duplicate column name: c"},
				{"alter table t add d int not null", "1/1: Cannot add a NOT NULL column with default value NULL"},
				{"select * from t", ""},
				{"update t set c = c || 'd' where k > 3", ""},
				{"delete from t where k = 2", ""},
				{"insert into t (k, a) values (2, 2)", ""},
				{"alter table t add d real default 1.5", ""},
				{"create index j on t (d, c desc)", ""},
				{"select * from t where d = 1.5 and c > 'c'", ""},
				{"insert into t values (5, 50, 'r', 'e', null)", ""},
				// On a table of the transaction, also one that was filled and emptied.
				{"create table n (k int primary key) strict, without rowid", ""},
				{"insert into n values (1)", ""},
				{"alter table n add v int not null", "1/1: Cannot add a NOT NULL column with default value NULL"},
				{"delete from n", ""},
				{"alter table n add v int not null", ""},
				{"insert into n values (1, 2)", ""},
				{"alter table n add w text default 'w'", ""},
				// On a table that is dropped, and made again.
				{"alter table e add v int not null", ""},
				{"insert into e values (1, 2, 3)", ""},
				{"drop table e", ""},
				{"alter table e add w int", "1/1: no such table: e"},
				{"create table e (k int primary key) strict, without rowid", ""},
				{"alter table e add w int not null", ""},
				{"insert into e values (7, 8)", ""},
			} {
				is.Equal(t, c.want, p.run(c.src).err, c.src)
			}
			p.end(false, commit)
			for _, empty := range []bool{false, true} {
				p.i.restart(empty, engine.Options{})
				p.same("a restart")
			}
			p.run("select * from t where a = 10")
		}
	})

	t.Run("should refuse a column that needs a table without rows on one whose rows the transaction deleted, and take what the refusal says to write", func(t *testing.T) {
		for _, c := range []struct{ add, constant string }{
			{"c int not null", "c int not null default 0"},
			{"c int not null default null", "c int not null default 0"},
			{"c int default (1 + 2)", "c int default 3"},
			{"c text not null default current_timestamp", "c text not null default ''"},
		} {
			p := newIndexPair(t, 0, addSetup...)
			begin := func() {
				p.begin(false)
				p.run("delete from t")
			}
			refused := func() {
				t.Helper()
				_, err := p.i.c.Exec(t.Context(), "alter table T add "+c.add)
				is.Error(t, stmt.ErrNotSupported, err)
				is.Equal(t, "s4ql: not supported: the column c, which only a table without rows takes, on the table t, whose rows the transaction deleted; add the column in a transaction of its own after this one, or give it a constant default other than NULL", err.Error())
			}
			begin()
			refused()
			// With the rows back, SQLite's error is the first.
			is.Equal(t, "", p.run("insert into t values (1, 2, 'x')").err)
			is.True(t, p.run("alter table t add "+c.add).err != "")
			is.Equal(t, "", p.run("delete from t").err)
			refused()
			p.end(false, false)

			// A constant default, in the transaction.
			begin()
			refused()
			is.Equal(t, "", p.run("alter table t add "+c.constant).err)
			is.Equal(t, "", p.run("insert into t (k, a) values (1, 2)").err)
			p.end(false, true)
			p.i.restart(true, engine.Options{})
			p.same("a replay of the log into an empty cache")

			// A transaction of its own, after the one that deleted the rows.
			p = newIndexPair(t, 0, addSetup...)
			begin()
			refused()
			p.end(false, true)
			is.Equal(t, "", p.run("alter table t add "+c.add).err)
			p.i.restart(true, engine.Options{})
			p.same("a replay of the log into an empty cache")
		}
	})

	t.Run("should refuse a default that makes a row that the transaction wrote too large, and take it before the write", func(t *testing.T) {
		const limit = 1000
		long, dflt := strings.Repeat("x", 700), strings.Repeat("y", 400)
		d := newDuo(t, limit, addSetup...)
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.i.exec("update t set b = '"+long+"' where k = 1").err)
		is.Equal(t, "18/18: string or blob too big", d.i.exec("alter table t add c text default '"+dflt+"'").err)
		is.Equal(t, "", d.i.exec("alter table t add c text default 'short'").err)
		is.NotError(t, d.i.c.Commit(t.Context()))
		before := d.i.state()
		d.i.restart(true, engine.Options{})
		is.Equal(t, before, d.i.state())

		// Where an earlier commit wrote the row, no commit object holds it with the column.
		is.Equal(t, "", d.i.exec("alter table t add d text default '"+dflt+"'").err)
		before = d.i.state()
		d.i.restart(true, engine.Options{})
		is.Equal(t, before, d.i.state())
	})

	t.Run("should add columns to a table whose key is of several columns, before the key in SQLite's text of the table", func(t *testing.T) {
		d := newDuo(t, 0, "create table p (a int, b text, c int, primary key (b, a)) strict, without rowid", "create index pi on p (c)", "insert into p values (1, 'x', 5), (2, 'x', 6), (1, 'y', null)")
		d.run("alter table p add n int not null default 7").ok()
		d.run("alter table p add d int primary key").is("1/1: Cannot add a PRIMARY KEY column")
		d.run("alter table p add s text").ok()
		d.run("insert into p values (3, 'x', 8, 9, 'new')").ok()
		d.run("insert into p (b, a, n) values ('x', 2, 1) on conflict (a, b) do update set n = excluded.n + n returning *").ok()
		d.run("select * from p where b = 'x' and n > 7 order by a desc").ok()
		for _, empty := range []bool{false, true} {
			d.same()
			d.i.restart(empty, engine.Options{})
			d.same()
		}
	})

	t.Run("should fail where SQLite's text of the column or of the table with it is too long, under a lowered length limit", func(t *testing.T) {
		const limit = 1000
		const short = "create table t (k int primary key) strict, without rowid"
		var added, tooBig, refused int
		for i, table := range []struct{ name, create string }{
			{"t", short},
			{"t", "create table t (k int primary key, a text default '" + strings.Repeat("a", 300) + "') strict, without rowid"},
			{`"a 'b' ""c"""`, `create table "a 'b' ""c""" (k int primary key, a text default '` + strings.Repeat("a", 500) + "') strict, without rowid"},
		} {
			columns := []string{"c text default '%s'", "c text not null default '''%s'''   ;"}
			if table.create == short {
				columns = append(columns, "c text /*%s*/ default 'x'")
			}
			from := 760 - (len(table.create) - len(short))
			for n := from; n <= from+250; n += 3 {
				for j, column := range columns {
					t.Run(fmt.Sprintf("table %v, column %v, %v bytes", i, j, n), func(t *testing.T) {
						d := newDuo(t, limit, table.create, "insert into "+table.name+" (k) values (1)")
						switch r := d.run("alter table " + table.name + " add " + fmt.Sprintf(column, strings.Repeat("x", n))); r.got.err {
						case "":
							added++
						case "not supported":
							refused++
							is.True(t, strings.Contains(r.got.message, "the column c of the table "), r.got.message)
						default:
							tooBig++
							r.is("18/18: string or blob too big")
						}
						d.same()
					})
				}
			}
		}
		is.True(t, added > 0 && tooBig > 0 && refused > 0, fmt.Sprint(added, " added, ", tooBig, " too big, ", refused, " refused"))
	})

	t.Run("should add columns in one text of several statements", func(t *testing.T) {
		d := newDuo(t, 0, addSetup...)
		src := "alter table t add c int not null default 1; -- one\nalter table t add d text; update t set d = 'd' where k = 2; insert into t values (9, 9, '9', 9, '9')"
		_, err := d.i.execAll(src)
		is.NotError(t, err)
		for _, s := range strings.Split(strings.ReplaceAll(src, "-- one\n", ""), "; ") {
			is.Equal(t, "", d.o.run(t, s).err)
		}
		d.same()
	})

	t.Run("should give the rows of a query that is open on another connection as they were, and the column to the next one", func(t *testing.T) {
		d := newDuo(t, 0, addSetup...)
		other := d.i.e.Conn()
		defer func() { is.NotError(t, other.Close(t.Context())) }()
		width := func(rows *engine.Rows) int {
			t.Helper()
			is.Equal(t, len(rows.Columns()), 3+strings.Count(fmt.Sprint(rows.Columns()), "{c "))
			n := 0
			for row, err := range rows.All() {
				is.NotError(t, err)
				is.Equal(t, len(rows.Columns()), len(row))
				n++
			}
			is.Equal(t, 3, n)
			return len(rows.Columns())
		}
		rows, err := other.Query(t.Context(), "select * from t")
		is.NotError(t, err)

		d.run("alter table t add c text not null default 'c'").ok()

		is.Equal(t, 3, width(rows))
		rows, err = other.Query(t.Context(), "select * from t")
		is.NotError(t, err)
		is.Equal(t, 4, width(rows))
	})

	t.Run("should say in the event of the statement its kind and its table, and annotate the commit with the text", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range addSetup {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"alter table T add c int; -- end", "add_column T ok"},
			{"alter table t add c int", "add_column t sqlite_error"},
			{"alter table t add d int not null", "add_column t sqlite_error"},
			{"alter table t rename column c to d", "  not_supported"},
		} {
			_ = i.exec(c.src)
			e, _ := h.last(t)
			is.Equal(t, c.want, fmt.Sprint(e[engine.AttrKind], " ", e[engine.AttrTable], " ", e[engine.AttrOutcome]), c.src)
		}
		annotations := logAnnotations(t, i.store)
		is.Equal(t, "[alter table T add c int;]", fmt.Sprint(annotations[len(annotations)-1]))
	})
}

// TestEngine_alterRewrites follows what the refusal of each other form of ALTER TABLE says to write,
// and compares the table with what SQLite's own form gives.
func TestEngine_alterRewrites(t *testing.T) {
	const rebuild = "; in one transaction, create a second table like it but without its foreign keys, copy the rows there with INSERT INTO ... SELECT, drop the table, create it "
	const children = ", and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way"
	for _, c := range []struct {
		name, src, message string
		// texts are what s4ql runs in one transaction in place of src.
		texts []string
	}{
		{"rename the table", "alter table t rename to u",
			"ALTER TABLE RENAME TO; in one transaction, create the table under the new name, also in a FOREIGN KEY to itself, copy the rows there with INSERT INTO ... SELECT, drop the old one, and create its indexes on the new one, and if a FOREIGN KEY of another table references this one, first copy the rows of that table to a second table without foreign keys and drop it, and last create it again with the new name in its FOREIGN KEY, copy its rows back, drop the second table, and create its indexes again, and for a table that references that one, do all this around it with its FOREIGN KEY unchanged",
			[]string{"create table u (k int primary key, a int not null default 5, b text) strict, without rowid", "insert into u select * from t", "drop table t", "create index i on u (a desc, b)"}},
		{"rename a column", "alter table t rename column a to c",
			"ALTER TABLE RENAME COLUMN" + rebuild + "with the new name of the column, copy the rows back, drop the second table, and create its indexes again" + children,
			[]string{"create table t2 (k int primary key, a int not null default 5, b text) strict, without rowid", "insert into t2 select * from t", "drop table t", "create table t (k int primary key, c int not null default 5, b text) strict, without rowid", "insert into t select * from t2", "drop table t2", "create index i on t (c desc, b)"}},
		{"set not null", "alter table t alter column b set not null",
			"ALTER TABLE ALTER COLUMN SET NOT NULL" + rebuild + "with NOT NULL on the column, copy the rows back, drop the second table, and create its indexes again" + children,
			[]string{"create table t2 (k int primary key, a int not null default 5, b text) strict, without rowid", "insert into t2 select * from t", "drop table t", "create table t (k int primary key, a int not null default 5, b text not null) strict, without rowid", "insert into t select * from t2", "drop table t2", "create index i on t (a desc, b)"}},
		{"drop not null", "alter table t alter a drop not null",
			"ALTER TABLE ALTER COLUMN DROP NOT NULL" + rebuild + "without NOT NULL on the column, copy the rows back, drop the second table, and create its indexes again" + children,
			[]string{"create table t2 (k int primary key, a int not null default 5, b text) strict, without rowid", "insert into t2 select * from t", "drop table t", "create table t (k int primary key, a int default 5, b text) strict, without rowid", "insert into t select * from t2", "drop table t2", "create index i on t (a desc, b)"}},
	} {
		t.Run("should "+c.name+" by the statements that the refusal says", func(t *testing.T) {
			p := newIndexPair(t, 0, "create table t (k int primary key, a int not null default 5, b text) strict, without rowid", "create index i on t (a desc, b)",
				"insert into t values (1, 10, 'x'), (2, 20, 'it''s'), (3, 10, '')")
			_, err := p.i.c.Exec(t.Context(), c.src)
			ns, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok)
			is.Equal(t, c.message, ns.What)
			is.Equal(t, 0, ns.Offset)

			is.Equal(t, "", p.o.run(t, c.src).err, c.src)
			is.NotError(t, p.i.c.Begin(t.Context()))
			for _, text := range c.texts {
				is.Equal(t, "", p.i.exec(text).err, text)
			}
			is.NotError(t, p.i.c.Commit(t.Context()))

			p.same("the rewrite of " + c.src)
			p.run("insert into " + map[bool]string{true: "u", false: "t"}[c.name == "rename the table"] + " (k) values (4)")
			p.i.restart(true, engine.Options{})
			p.same("a replay of the log into an empty cache")
		})
	}

	t.Run("should keep a value of a column once by the statements that the refusal of UNIQUE says, and add no check or constraint", func(t *testing.T) {
		p := newIndexPair(t, 0, addSetup...)
		for src, message := range map[string]string{
			"alter table t add c int unique":                    "UNIQUE on an added column; add the column without it, without NOT NULL, and without a default, and then write CREATE UNIQUE INDEX on it",
			"alter table t add c int not null unique default 1": "UNIQUE on an added column; add the column without it, without NOT NULL, and without a default, and then write CREATE UNIQUE INDEX on it",
			"alter table t add constraint x check (a > 0)":      "ALTER TABLE ADD CHECK; check the values in the application, those of the rows that the table has and those of each later write",
			"alter table t drop constraint x":                   "ALTER TABLE DROP CONSTRAINT, since no table has a constraint with a name",
		} {
			_, err := p.i.c.Exec(t.Context(), src)
			ns, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, src)
			is.Equal(t, message, ns.What)
		}
		is.Equal(t, "1/1: Cannot add a UNIQUE column", p.o.run(t, "alter table t add c int unique").err)

		// The rows that the table has hold NULL there, which are never equal, and what is written later is held apart.
		is.Equal(t, "", p.run("alter table t add c int").err)
		is.Equal(t, "", p.run("create unique index u on t (c)").err)
		var refused int
		for _, w := range [][2]int64{{1, 7}, {2, 8}, {3, 7}, {1, 7}, {4, 9}, {5, 8}} {
			src := "update t set c = ? where k = ?"
			if w[0] > 3 {
				src = "insert into t (c, k, a) values (?, ?, 1)"
			}
			if err := p.run(src, w[1], w[0]).err; err != "" {
				is.Equal(t, "19/2067: UNIQUE constraint failed: t.c", err)
				refused++
			}
		}
		is.Equal(t, 2, refused)
		p.same("the writes")
		p.i.restart(true, engine.Options{})
		p.same("a replay of the log into an empty cache")
	})
}

// follow the statement of src, which o just ran with args and answered with a, where o has a twin: SQLite
// runs it on the twin as well, which must answer it alike, and an ALTER TABLE ADD COLUMN that added a
// column makes the twin's table again, created with the column from the start, with the same rows. It
// keeps [oracle.filled] too.
func (o *oracle) follow(t testing.TB, src string, args []any, a answer) {
	t.Helper()
	switch src {
	case "begin", "begin immediate":
		o.fill(t)
	case "commit", "rollback":
		o.filled = nil
	}
	if strings.Contains(strings.ToLower(src), "drop") && a.err == "" && o.filled != nil {
		if drop, ok := stmtOf(src).(*stmt.DropTable); ok {
			delete(o.filled, drop.Table.Fold())
		}
	}
	if o.twin == nil {
		return
	}
	if add, ok := stmtOf(src).(*stmt.AddColumn); ok && a.err == "" {
		o.twin.createWith(t, add)
		table := stmttest.Quote(add.Table.Value)
		for _, q := range []struct {
			src  string
			args []any
		}{
			{"select * from " + table, nil},
			{"select name, type, \"notnull\", dflt_value, pk from pragma_table_xinfo(?)", []any{add.Table.Value}},
		} {
			got, want := o.runAsWritten(t, q.src, q.args...), o.twin.runAsWritten(t, q.src, q.args...)
			is.Equal(t, "", got.err, q.src)
			if got.String() != want.String() {
				t.Fatalf("%q: after %q, SQLite gives\n%v\nand for the table that was created with the column\n%v", q.src, src, got, want)
			}
		}
		return
	}
	if want := o.twin.run(t, src, args...); want.String() != a.String() || want.offset != a.offset {
		t.Fatalf("%q with %#v: SQLite gives\n%v\nand for the tables that were created with the columns that were added\n%v", src, args, a, want)
	}
}

// fill [oracle.filled] with the tables that hold a row, as at the begin of a write transaction.
func (o *oracle) fill(t testing.TB) {
	t.Helper()
	o.filled = map[string]bool{}
	for name := range o.tables(t) {
		o.filled[name] = o.hasRows(t, name)
	}
}

// createWith makes the table of add again: created with its columns and that of
// add, and with its rows, each inserted without a value for that column, and its indexes.
func (o *oracle) createWith(t testing.TB, add *stmt.AddColumn) {
	t.Helper()
	name, columns := o.columns(t, add.Table.Value)
	table := stmttest.Quote(name)
	var names, marks []string
	for _, c := range columns {
		names, marks = append(names, stmttest.Quote(c.Name)), append(marks, "?")
	}
	rows := o.rawRows(t, "select * from "+table)
	texts := o.rawRows(t, "select sql from sqlite_schema where tbl_name = ? order by type = 'index', rowid", name)
	limit := o.limit
	o.lengthLimit(t, 0)
	defer o.lengthLimit(t, limit)
	is.Equal(t, "", o.run(t, "drop table "+table).err)
	for i, text := range texts {
		create := text[0].(string)
		if end := strings.LastIndex(create, ")"); i == 0 {
			create = create[:end] + ", " + add.SQL + create[end:]
		}
		is.Equal(t, "", o.run(t, create).err, create)
	}
	for _, row := range rows {
		is.Equal(t, "", o.run(t, "insert into "+table+" ("+strings.Join(names, ", ")+") values ("+strings.Join(marks, ", ")+")", row...).err)
	}
}

// hasRows reports whether the table of the name holds a row.
func (o *oracle) hasRows(t testing.TB, name string) bool {
	t.Helper()
	a := o.runAsWritten(t, "select 1 from "+stmttest.Quote(name)+" limit 1")
	is.Equal(t, "", a.err, name)
	return len(a.rows) > 0
}

// addState of the table of the name in o, for [stmttest.RuleOfAdd], in a read-only transaction if readOnly.
func (o *oracle) addState(t testing.TB, table stmt.Name, readOnly bool) stmttest.AddState {
	t.Helper()
	st := stmttest.AddState{ReadOnly: readOnly}
	name, columns := o.columns(t, table.Value)
	if columns == nil {
		return st
	}
	st.Table, st.Rows = name, o.hasRows(t, name)
	for _, c := range columns {
		st.Columns = append(st.Columns, c.Name)
	}
	st.Emptied = o.filled[table.Fold()] && !st.Rows
	return st
}

// addsColumns sets the pair up for a sequence of the profile, if it is [stmttest.AddColumns].
func (p *pair) addsColumns(profile *stmttest.Profile) {
	p.t.Helper()
	if p.adds = profile == stmttest.AddColumns; p.adds {
		p.o.twin = newOracle(p.t)
		p.o.lengthLimit(p.t, p.o.limit)
	}
}

// addReached counts with count what the call c of the profile of the columns that are added reached,
// whose answer has the error err: the kind of its statement and its outcome, on a table that a column was
// added to.
func addReached(c stmttest.Call, err string, count func(kind string)) {
	s := stmtOf(c.Src)
	if s == nil {
		return
	}
	if c.Follows != "" && err == "" {
		count("advice followed: " + c.Follows)
	}
	kind := strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt."))
	if kind == "addcolumn" || kind == "createtable" || kind == "droptable" || kind == "dropindex" || !stmttest.NamesAdded(c.Src) {
		return
	}
	switch {
	case err == "":
		err = "ok"
	case strings.Contains(err, " values were supplied"):
		err = "values were supplied"
	case strings.Contains(err, " has no column named "):
		err = "has no column named"
	case strings.Contains(err, ": "):
		_, err, _ = strings.Cut(err, ": ")
		err, _, _ = strings.Cut(err, ": ")
	}
	count(kind + " that names an added column: " + err)
}

// judgeAdd runs s, an ALTER TABLE ADD COLUMN of the text src, on the database of o, in a read-only
// transaction if readOnly, and compares the engine's answer got and the event of the statement with
// [stmttest.RuleOfAdd] and with SQLite. An answer that is not known is of a statement of the log, which
// succeeded. A statement that s4ql refuses does not run in SQLite. It counts with count what the statement
// reached, and gives the rows that the table holds after it, in the order of its key, or nil, and what is
// wrong, or "".
func judgeAdd(t testing.TB, o *oracle, src string, s *stmt.AddColumn, known bool, got answer, event map[string]string, readOnly bool, count func(string)) (rows []string, failure string) {
	t.Helper()
	fail := func(format string, args ...any) ([]string, string) {
		return nil, fmt.Sprintf("%q: %v", src, fmt.Sprintf(format, args...))
	}
	st := o.addState(t, s.Table, readOnly)
	rule := stmttest.RuleOfAdd(s, st)
	ruled, outcome := answer{}, "ok"
	switch {
	case rule.Refusal != "":
		ruled, outcome = answer{err: "not supported", message: rule.Refusal}, "not_supported"
	case rule.Err != "":
		// The extended code of each of the errors is its code.
		code, _, _ := strings.Cut(rule.Err, ": ")
		ruled, outcome = answer{err: code + "/" + rule.Err}, "sqlite_error"
	}
	switch {
	case !known && ruled.err != "":
		return fail("the column is in the log, and the rules give %v (%v)", ruled.err, ruled.message)
	case !known:
	case got.err != ruled.err || ruled.message != "" && got.message != ruled.message:
		return fail("the engine gives %v (%q), and the rules %v (%q)", got, got.message, ruled, ruled.message)
	case event == nil:
		return fail("the statement logs no event")
	case event[engine.AttrKind] != "add_column" || event[engine.AttrTable] != s.Table.Value || event[engine.AttrOutcome] != outcome:
		return fail("the event of the statement is %v, and its outcome %v", event, outcome)
	}
	rule.Kinds(count)
	if rule.Refusal != "" {
		return nil, ""
	}
	var before, keys []string
	read := ""
	if st.Table != "" {
		_, columns := o.columns(t, st.Table)
		for _, c := range columns {
			if c.PrimaryKey {
				keys = append(keys, stmttest.Quote(c.Name))
			}
		}
		read = "select * from " + stmttest.Quote(st.Table) + " order by " + strings.Join(keys, ", ")
		held := o.unlimited(t, read)
		is.Equal(t, "", held.err, read)
		before = held.rows
	}
	if want := o.run(t, src); want.err != ruled.err {
		return fail("the rules give %v, and SQLite %v", ruled, want)
	}
	if rule.Err != "" {
		return nil, ""
	}
	var value string
	switch v := rule.Value.(type) {
	case stmt.Integer:
		value = fmt.Sprint(int64(v))
	case stmt.Real:
		// The table stores -0.0 as 0.0.
		value = realText(float64(v) + 0)
	case stmt.Text:
		value = strconv.Quote(string(v))
	case stmt.Blob:
		value = blobText(v)
	case stmt.Null:
		value = "null"
	}
	rows = []string{}
	for _, row := range before {
		rows = append(rows, row+","+value)
	}
	if after := o.unlimited(t, read); after.err != "" || !slices.Equal(rows, after.rows) {
		return fail("SQLite holds the rows %v, and by the rules it holds %v", after, rows)
	}
	return rows, ""
}

// checkAddColumn runs the call c of s on both instances of the pair and in SQLite, as [judgeAdd] says, and
// compares the rows of the table in each instance after it with those of the rules.
func (p *pair) checkAddColumn(c stmttest.Call, s *stmt.AddColumn) string {
	t := p.t
	t.Helper()
	count := func(string) {}
	if p.adds {
		count = func(kind string) { p.count("addcolumn: " + kind) }
	}
	got, event, instances, failure := p.runOnSchema(c, "add_column", s.Table.Value)
	if failure != "" {
		return failure
	}
	if failure := judgeAdvice(c, got, func(string) {}); failure != "" && !strings.Contains(got.message, "whose rows the transaction deleted") {
		return fmt.Sprintf("%q: %v", c.Src, failure)
	}
	if kind, failure := checkArguments(c, got); kind != "" {
		return failure
	}
	rows, failure := judgeAdd(t, p.o, c.Src, s, true, got, event, p.readOnly, count)
	if failure != "" {
		return failure
	}
	if got.err == "not supported" {
		p.y.excused("a column that only a table without rows takes, on one that the transaction emptied, checked against s4ql's rule")
	} else {
		p.y.compared()
	}
	return p.afterSchema(c, s.Table.Value, got, rows, instances)
}

// runOnSchema runs the call c of an ALTER TABLE of the table on both instances of the pair, which must give the
// same answer, and gives it, the event of the statement, whose kind is kind, the instances that ran it, and what
// is wrong, or "".
func (p *pair) runOnSchema(c stmttest.Call, kind, table string) (got answer, event map[string]string, instances []*instance, failure string) {
	p.t.Helper()
	instances = []*instance{p.i, p.other}
	if p.walking {
		// The other instance runs the whole text, after the instance has run its statements.
		instances = instances[:1]
	}
	var answers []answer
	for n, i := range instances {
		if i.events != nil {
			i.events.keep(true)
		}
		if c.Query {
			answers = append(answers, i.queryValues(c.Src, values(c.Args)))
		} else {
			answers = append(answers, i.execValues(c.Src, values(c.Args)))
		}
		if n > 0 {
			if answers[n].String() != answers[0].String() || answers[n].message != answers[0].message {
				return got, event, instances, fmt.Sprintf("%q: an engine gives %v (%q), and the other %v (%q)", c.Src, answers[0], answers[0].message, answers[n], answers[n].message)
			}
		} else if event = (map[string]string{engine.AttrKind: kind, engine.AttrTable: table}); i.events != nil {
			event = i.events.keep(false)
		}
		if i.events == nil {
			// An instance on a database in memory has no events.
			event[engine.AttrOutcome] = map[string]string{"": "ok", "not supported": "not_supported"}[answers[0].err]
			if event[engine.AttrOutcome] == "" {
				event[engine.AttrOutcome] = "sqlite_error"
			}
		} else if n > 0 {
			i.events.keep(false)
		}
	}
	got = answers[0]
	p.last = got
	p.y.add(c.Src, got)
	return got, event, instances, ""
}

// afterSchema checks what the call c of an ALTER TABLE of the table left, whose answer is got: no count of
// changes, no rows of its own, and in each of the instances the rows of the table, unless they are nil. It gives
// what is wrong, or "".
func (p *pair) afterSchema(c stmttest.Call, table string, got answer, rows []string, instances []*instance) string {
	p.t.Helper()
	if got.result.SetsChanges {
		return fmt.Sprintf("%q: the engine's result sets the count of changes, %+v", c.Src, got.result)
	}
	if got.columns != "" || len(got.rows) > 0 {
		return fmt.Sprintf("%q: the engine gives the columns %q and the rows %v", c.Src, got.columns, got.rows)
	}
	// A statement of a text of several runs beside no other, whose event and count the text would not have.
	if rows != nil && !p.walking {
		read := "select * from " + stmttest.Quote(table)
		columns := p.o.runAsWritten(p.t, read+" limit 0").columns
		for _, i := range instances {
			held := i.queryValues(read, nil)
			if held.err != "" || held.columns != columns || !slices.Equal(slices.Sorted(slices.Values(held.rows)), slices.Sorted(slices.Values(rows))) {
				return fmt.Sprintf("%q: the engine holds the rows %v after it, and by the rules it holds %v", c.Src, held, rows)
			}
		}
	}
	if changes, _ := p.o.changes(p.t); changes != p.prev || changes != p.i.changes {
		return fmt.Sprintf("%q: SQLite counts %v changes, and %v before it, and the engine's results %v", c.Src, changes, p.prev, p.i.changes)
	}
	return ""
}

// newOracle for the statements of the run, with a twin for the profile of the columns that are added.
func (r *run) newOracle() *oracle {
	r.t.Helper()
	o := newOracle(r.t)
	if r.q.Profile() == stmttest.AddColumns {
		o.twin = newOracle(r.t)
	}
	return o
}

// addColumn runs s, of the text src, on the database of o, as [judgeAdd] says, and checks the answer of the
// attempt a, which may be nil for a statement of the log whose answer is not to be checked. where says
// what ran the statement, for the counts.
func (r *run) addColumn(o *oracle, a *attempt, s *stmt.AddColumn, src string, readOnly bool, where string) string {
	r.t.Helper()
	if a == nil || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused {
		_, failure := judgeAdd(r.t, o, src, s, false, answer{}, nil, readOnly, func(string) {})
		return failure
	}
	r.mu.Lock()
	event := a.event
	r.mu.Unlock()
	_, failure := judgeAdd(r.t, o, src, s, true, a.answer, event, readOnly, func(kind string) { r.event("addcolumn: " + kind) })
	if failure == "" {
		r.event("columns added " + where + ", judged by the rules")
	}
	return failure
}
