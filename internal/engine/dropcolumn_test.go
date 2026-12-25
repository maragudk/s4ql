package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
)

const (
	strictTail = ") strict, without rowid"
	// The advice of the refusal of a column that a constraint holds, after the constraint.
	dropRebuild = " of the table holds; in one transaction, read all rows, drop the table, create it without the column and the constraints that hold it, insert the rows without its value, and create its indexes again" +
		", and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way, and if one references the table itself, insert all rows in one INSERT"
)

// everywhere requires that p holds the same as SQLite, also after a restart on its cache and after a replay of
// the log into an empty one.
func (p *indexPair) everywhere(what string) {
	p.t.Helper()
	p.same(what)
	for _, empty := range []bool{false, true} {
		p.i.restart(empty, engine.Options{})
		p.same(fmt.Sprintf("%v, and a restart (on an empty cache: %v)", what, empty))
	}
}

func TestEngine_dropColumn(t *testing.T) {
	t.Run("should drop a column at every position with its values, also the last one besides the key", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table T (a int not null default 5, b text default 'x, y', k int, c real, j text, d blob, primary key (j, k)"+strictTail,
			"create index i on t (c desc, k)", "create unique index u on t (b)",
			"insert into t (b, k, c, j, d) values ('p', 1, 1.5, 'j', x'01'), ('q', 2, null, 'j', null), (null, 3, -2.0, 'i', x'')")
		for _, src := range []string{"alter table t drop column a", "ALTER TABLE \"t\" DROP D ;", "drop index u", "alter table T drop \"B\"", "drop index i", "alter table t drop c -- the last one"} {
			is.Equal(t, "", p.run(src).err, src)
			p.everywhere(src)
			p.run("select * from t")
			p.run("select count(*), max(k) from t where j = 'j'")
		}
		is.Equal(t, "", p.run("insert into t values (4, 'z')").err)
		is.Equal(t, "", p.run("update t set k = k + 10 where j = 'j' and k = 1").err)
		p.everywhere("writes to a table that is only its key")
	})

	t.Run("should fail with SQLite's errors in SQLite's order", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"alter table nosuch drop k", "1/1: no such table: nosuch"},
			{`alter table "No""such" drop k`, `1/1: no such table: No"such`},
			{"alter table t drop nosuch", `1/1: no such column: "nosuch"`},
			{`alter table t drop "No""such"`, `1/1: no such column: ""No""such""`},
			{"alter table t drop rowid", `1/1: no such column: "rowid"`},
			{"alter table t drop K", `1/1: cannot drop PRIMARY KEY column: "K"`},
			{`alter table t drop "k"`, `1/1: cannot drop PRIMARY KEY column: "k"`},
			{"alter table pair drop b", `1/1: cannot drop PRIMARY KEY column: "b"`},
			// The key comes before every other thing that holds the column.
			{"alter table held drop k", `1/1: cannot drop PRIMARY KEY column: "k"`},
		} {
			p := newIndexPair(t, 0, "create table t (k int primary key, a int"+strictTail, "create table pair (a int, b int, c int, primary key (a, b)"+strictTail,
				"create table held (k int primary key references t (k), a int, unique (a, k)"+strictTail, "create index h on held (k)", "insert into t values (1, 2)")
			is.Equal(t, c.want, p.run(c.src).err)
			p.begin(true)
			p.run(c.src)
			// The write of a statement that has no error of its own.
			is.Equal(t, "8/8: attempt to write a readonly database", p.run("alter table t drop a").err)
			p.end(true, false)
			p.begin(false)
			is.Equal(t, c.want, p.run(c.src).err)
			is.Equal(t, "", p.run("insert into t values (2, 3)").err)
			p.end(false, true)
		}
	})

	t.Run("should never give the values of the dropped column again to one that is added with its name", func(t *testing.T) {
		for _, c := range []struct{ name, create, insert, add string }{
			{"another type and default", "b text", "'old'", "b int default 7"},
			{"another type without a default", "b text not null", "'old'", "b blob"},
			{"the same type and default", "b text default 'd'", "'old'", "b text default 'd'"},
			{"the same type without a default", "b int", "9", "b int"},
			{"a default that the rows held", "b int default 1", "1", "b int not null default 2"},
			{"a name in another case", "b int", "9", `"B" int default 3`},
		} {
			for _, together := range []bool{false, true} {
				for _, written := range []bool{false, true} {
					t.Run(fmt.Sprintf("%v, in one transaction: %v, with rows of the transaction: %v", c.name, together, written), func(t *testing.T) {
						p := newIndexPair(t, 0, "create table t (k int primary key, a int, "+c.create+", z int default 5"+strictTail,
							"insert into t (k, a, b) values (1, 10, "+c.insert+"), (2, 20, "+c.insert+")")
						// The cache is behind the log by all of it.
						late := p.i
						if together {
							p.begin(false)
						}
						if written {
							is.Equal(t, "", p.run("insert into t (k, a, b) values (3, 30, "+c.insert+")").err)
							is.Equal(t, "", p.run("update t set b = "+c.insert+", z = 6 where k = 1").err)
						}
						is.Equal(t, "", p.run("alter table t drop b").err)
						p.run("select * from t")
						if written {
							is.Equal(t, "", p.run("update t set a = a + 1 where k = 2").err)
						}
						is.Equal(t, "", p.run("alter table t add "+c.add).err)
						p.run("select * from t")
						p.run("select k, b from t where b is null")
						if written {
							is.Equal(t, "", p.run("insert into t (k, a) values (4, 40)").err)
							is.Equal(t, "", p.run("update t set z = 8 where k = 3").err)
						}
						if together {
							p.end(false, true)
						}
						is.True(t, late == p.i)
						p.everywhere("the drop and the add")
						is.Equal(t, "", p.run("create index i on t (b, k)").err)
						p.run("select k from t where b is not null order by k")
						p.everywhere("an index on the new column")
					})
				}
			}
		}
	})

	t.Run("should drop a column that was added, whose rows still hold the default of the ones that were added after it", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table t (k int primary key, a int"+strictTail, "insert into t values (1, 10), (2, 20)")
		for _, src := range []string{
			"alter table t add b int not null default 7", "alter table t add c text default 'c'", "alter table t add d real default 1.5",
			"update t set d = 2.5 where k = 1", "alter table t drop b", "alter table t drop a", "alter table t add a blob default x'0a'", "alter table t drop c",
			"insert into t (k) values (3)", "alter table t drop d",
		} {
			is.Equal(t, "", p.run(src).err, src)
			p.everywhere(src)
		}
	})

	t.Run("should drop columns beside changes of the table's rows and its indexes in one commit, and undo them with a roll back", func(t *testing.T) {
		for _, commit := range []bool{true, false} {
			p := newIndexPair(t, 0, "create table t (k int primary key, a int, b text, c int default 3, d int"+strictTail, "create index ia on t (a)", "create unique index uc on t (c, d)", "create index ib on t (b)",
				"create table other (k int primary key, a int, b int"+strictTail,
				"insert into t values (1, 10, 'x', 1, 1), (2, 20, 'y', 2, 2), (3, 30, 'z', 3, null)", "insert into other values (1, 2, 3)")
			p.begin(false)
			for _, c := range []struct{ src, want string }{
				{"update t set b = 'w', c = 9 where k = 1", ""},
				{"delete from t where k = 2", ""},
				{"insert into t values (4, 40, 'v', 4, 4)", ""},
				{"drop index ib", ""},
				{"alter table t drop b", ""},
				{"alter table t drop b", `1/1: no such column: "b"`},
				{"select b from t", "1/1: no such column: b"},
				{"select * from t", ""},
				{"insert into t values (5, 50, 'u', 5, 5)", "1/1: table t has 4 columns but 5 values were supplied"},
				{"insert into t values (5, 50, 5, 5)", ""},
				{"update t set a = a + 1 where c > 3", ""},
				{"select k from t where a = 51", ""},
				{"insert into t values (6, 60, 5, 5)", "19/2067: UNIQUE constraint failed: t.c, t.d"},
				{"alter table other drop a", ""},
				{"insert into other values (2, 9)", ""},
				{"alter table other add a text default 'new'", ""},
				{"drop index ia", ""},
				{"alter table t drop a", ""},
				{"create index ia on t (d desc)", ""},
				{"insert into t (k, c, d) values (2, 0, 1) on conflict (k) do update set d = 7", ""},
				{"select * from t where d > 0 order by d", ""},
				// On a table of the transaction, and on one that is made again.
				{"create table n (k int primary key, x int, y int" + strictTail, ""},
				{"insert into n values (1, 2, 3)", ""},
				{"alter table n drop x", ""},
				{"insert into n values (2, 4)", ""},
				{"drop table other", ""},
				{"alter table other drop b", "1/1: no such table: other"},
				{"create table other (k int primary key, b int, c int" + strictTail, ""},
				{"insert into other values (7, 8, 9)", ""},
				{"alter table other drop b", ""},
			} {
				is.Equal(t, c.want, p.run(c.src).err, c.src)
			}
			p.end(false, commit)
			p.everywhere("the transaction")
			p.run("select * from t")
		}
	})

	t.Run("should drop the foreign key that is written on the column, and move the columns of the others", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table p (x int primary key, u int unique"+strictTail,
			"create table c (k int primary key, a int references p (x), z int, b int references p (u) on delete cascade, up int references c (k) on delete set null"+strictTail,
			"insert into p values (1, 10), (2, 20), (3, null)", "insert into c values (1, 1, 0, 10, null), (2, 1, 0, 20, 1), (3, 2, 0, null, 2)")
		is.Equal(t, "19/787: FOREIGN KEY constraint failed", p.run("delete from p where x = 1").err)
		is.Equal(t, "", p.run("alter table c drop a").err)
		p.everywhere("the drop of a column with a foreign key")
		is.Equal(t, "", p.run("insert into c values (4, 0, 20, 4)").err)
		is.Equal(t, "19/787: FOREIGN KEY constraint failed", p.run("insert into c values (5, 0, 99, null)").err)
		is.Equal(t, "", p.run("alter table c drop z").err)
		// The actions of the keys that are left: the row of c with b goes, and up of the row that names it is null.
		is.Equal(t, "", p.run("delete from p where x = 1").err)
		p.everywhere("the actions of the keys that are left")
		is.Equal(t, "", p.run("alter table c drop b").err)
		// Nothing references the table any more.
		is.Equal(t, "", p.run("drop table p").err)
		is.Equal(t, "", p.run("delete from c where k = 2").err)
		is.Equal(t, "19/787: FOREIGN KEY constraint failed", p.run("update c set up = 77 where k = 3").err)
		p.everywhere("the last key")
	})

	t.Run("should drop a column of a table that others reference, and of one that references itself", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table p (a int, x int, b int, y int, primary key (x, y)"+strictTail, "create unique index u on p (y)",
			"create table c (k int primary key, y int references p (y) on delete cascade, x int, z int, foreign key (x, y) references p (x, y)"+strictTail,
			"insert into p values (0, 1, 0, 1), (0, 2, 0, 2)", "insert into c values (1, 1, 1, 0), (2, 2, 2, 0)")
		is.Equal(t, "", p.run("alter table p drop a").err)
		is.Equal(t, "19/787: FOREIGN KEY constraint failed", p.run("insert into c values (3, 3, 1, 0)").err)
		is.Equal(t, "", p.run("alter table p drop column b").err)
		is.Equal(t, "", p.run("alter table c drop column z").err)
		is.Equal(t, "", p.run("delete from p where y = 1").err)
		p.everywhere("drops of the parent and the child")
	})

	t.Run("should change no row that a query on another connection still reads", func(t *testing.T) {
		d := newDuo(t, 0, addSetup...)
		other := d.i.e.Conn()
		defer func() { is.NotError(t, other.Close(t.Context())) }()
		rows, err := other.Query(t.Context(), "select * from t")
		is.NotError(t, err)

		d.run("alter table t drop b").ok()

		for want, rows := range map[int]*engine.Rows{3: rows} {
			is.Equal(t, want, len(rows.Columns()))
			for row, err := range rows.All() {
				is.NotError(t, err)
				is.Equal(t, want, len(row))
			}
		}
		rows, err = other.Query(t.Context(), "select * from t")
		is.NotError(t, err)
		is.Equal(t, 2, len(rows.Columns()))
		for row, err := range rows.All() {
			is.NotError(t, err)
			is.Equal(t, 2, len(row))
		}
	})

	t.Run("should drop columns in one text of several statements", func(t *testing.T) {
		d := newDuo(t, 0, addSetup...)
		parts := []string{"alter table t drop b", "alter table t add b int default 4", "insert into t values (9, 9, 9)", "update t set b = b + 1", "alter table e drop a"}
		_, err := d.i.execAll(strings.Join(parts, "; ") + ";")
		is.NotError(t, err)
		for _, s := range parts {
			is.Equal(t, "", d.o.run(t, s).err)
		}
		d.same()
	})

	t.Run("should fail with SQLite's error where a row is too big without the column, under a lowered length limit, and leave the transaction as it was", func(t *testing.T) {
		const limit = 1000
		d := newDuo(t, limit, "create table t (k int primary key, a text, b int"+strictTail, "insert into t values (1, '"+strings.Repeat("a", 700)+"', 1)",
			"alter table t add c text default '"+strings.Repeat("c", 400)+"'")
		d.begin()
		d.run("insert into t (k, c) values (2, 'short')").ok()
		d.run("alter table t drop b").is("18/18: string or blob too big")
		d.run("insert into t (k, b, c) values (3, 1, 'short')").ok()
		// SQLite writes only the rows that it finds.
		d.run("update t set c = null where k = 1").ok()
		d.run("alter table t drop b").ok()
		d.end(true)
		want := d.same()
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, d.i.state())
	})

	t.Run("should say in the event of the statement its kind and its table, and annotate the commit with the text", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range addSetup {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"alter table T drop b; -- end", "drop_column T ok"},
			{"alter table t drop b", "drop_column t sqlite_error"},
			{"alter table t drop k", "drop_column t sqlite_error"},
			{"alter table t drop a", "drop_column t not_supported"},
		} {
			_ = i.exec(c.src)
			e, _ := h.last(t)
			is.Equal(t, c.want, fmt.Sprint(e[engine.AttrKind], " ", e[engine.AttrTable], " ", e[engine.AttrOutcome]), c.src)
		}
		annotations := logAnnotations(t, i.store)
		is.Equal(t, "[alter table T drop b;]", fmt.Sprint(annotations[len(annotations)-1]))
	})
}

// TestEngine_dropColumnRewrites follows what each refusal of a drop says to write, and compares the rows with
// those that SQLite gives for the same statements, which refuses the drop too.
func TestEngine_dropColumnRewrites(t *testing.T) {
	const create = "create table t (k int primary key, a int, b int, c text"
	const rows = "insert into t values (1, 10, 100, 'x'), (2, 20, 200, 'y'), (3, null, null, null)"
	const rebuilt = "insert into t values (1, 100, 'x'), (2, 200, 'y'), (3, null, null)"
	const parent = "create table p (x int primary key" + strictTail
	for _, c := range []struct {
		name    string
		setup   []string
		refused string
		what    string
		// sqlite is SQLite's error for the refused statement.
		sqlite string
		// rewrite runs in one transaction in place of the refused statement.
		rewrite []string
	}{
		{"an index", []string{create + strictTail, "create index i on t (b, a)", rows}, "alter table t drop A",
			"ALTER TABLE DROP COLUMN of the column a, which an index holds; first write DROP INDEX i", "error in index i after drop column: no such column: a",
			[]string{"drop index i", "alter table t drop A"}},
		{"two indexes, one of them with a name that needs quotes", []string{create + strictTail, `create unique index "my i" on t (a)`, "create index j on t (c)", "create index h on t (a desc, c)", rows}, "alter table t drop a",
			`ALTER TABLE DROP COLUMN of the column a, which an index holds; first write DROP INDEX "my i" and DROP INDEX h`, "error in index my i after drop column: no such column: a",
			[]string{`drop index "my i"`, "drop index h", "alter table t drop a"}},
		{"a unique on the column", []string{"create table t (k int primary key, a int unique, b int, c text" + strictTail, "create index i on t (c)", rows}, "alter table t drop a",
			"ALTER TABLE DROP COLUMN of the column a, which a UNIQUE" + dropRebuild, `cannot drop UNIQUE column: "a"`,
			[]string{"drop table t", "create table t (k int primary key, b int, c text" + strictTail, rebuilt, "create index i on t (c)"}},
		{"a unique after the columns, and an index", []string{create + ", unique (b, a)" + strictTail, "create index i on t (a)", rows}, "alter table t drop a",
			"ALTER TABLE DROP COLUMN of the column a, which a UNIQUE" + dropRebuild, "error in table t after drop column: no such column: a",
			[]string{"drop table t", "create table t (k int primary key, b int, c text" + strictTail, rebuilt}},
		{"a foreign key after the columns", []string{parent, "insert into p values (10), (20)", create + ", foreign key (a) references p (x)" + strictTail, rows}, "alter table t drop a",
			"ALTER TABLE DROP COLUMN of the column a, which a FOREIGN KEY" + dropRebuild, `error in table t after drop column: unknown column "a" in foreign key definition`,
			[]string{"drop table t", "create table t (k int primary key, b int, c text" + strictTail, rebuilt}},
		{"a unique that another table references", []string{"create table t (k int primary key, a int unique, b int, c text" + strictTail, rows, "create table d (k int primary key, a int references t (a)" + strictTail, "insert into d values (1, 20)"}, "alter table t drop a",
			"ALTER TABLE DROP COLUMN of the column a, which a UNIQUE" + dropRebuild, `cannot drop UNIQUE column: "a"`,
			[]string{"drop table d", "drop table t", "create table t (k int primary key, b int, c text" + strictTail, rebuilt, "create table d (k int primary key, a int" + strictTail, "insert into d values (1, 20)"}},
	} {
		t.Run("should drop a column that is held by "+c.name+", by the statements that the refusal says", func(t *testing.T) {
			p := newIndexPair(t, 0, c.setup...)
			_, err := p.i.c.Exec(t.Context(), c.refused)
			ns, ok := errors.AsType[*stmt.NotSupportedError](err)
			is.True(t, ok, fmt.Sprint(err))
			is.Equal(t, c.what, ns.What)
			is.Equal(t, strings.LastIndex(c.refused, " ")+1, ns.Offset)
			is.Equal(t, "1/1: "+c.sqlite, p.o.run(t, c.refused).err)
			p.same("the refusal")

			p.begin(false)
			for _, src := range c.rewrite {
				is.Equal(t, "", p.run(src).err, src)
			}
			p.end(false, true)
			p.everywhere("the rewrite of " + c.refused)
			_, columns := p.o.columns(t, "t")
			for _, column := range columns {
				is.True(t, column.Name != "a")
			}
		})
	}

	t.Run("should drop tables that reference each other by the statements that the refusal of DROP TABLE says", func(t *testing.T) {
		const what = "DROP TABLE of a table that a FOREIGN KEY references, as %v does, while this table references that one too; first break the cycle with %v"
		for _, c := range []struct {
			name, refused, what string
			setup, rewrite      []string
		}{
			{"two tables", "drop table b", fmt.Sprintf(what, "a", "ALTER TABLE a DROP COLUMN b"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int, foreign key (a) references a (k)" + strictTail, "alter table a add b int references b (k)",
					"insert into a values (1, null)", "insert into b values (1, 1)", "update a set b = 1"},
				[]string{"alter table a drop column b", "drop table b", "drop table a"}},
			{"two tables, from the other one", "drop table a", fmt.Sprintf(what, "b", "ALTER TABLE a DROP COLUMN b"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int, foreign key (a) references a (k)" + strictTail, "alter table a add b int references b (k)"},
				[]string{"alter table a drop column b", "drop table b", "drop table a"}},
			{"three tables, a column with an index, and names that need quotes", `drop table "a a"`, fmt.Sprintf(what, "b", `DROP INDEX i and DROP INDEX "to" and then ALTER TABLE "a a" DROP COLUMN "table"`),
				[]string{`create table "a a" (k int primary key` + strictTail, `create table b (k int primary key references "a a" (k)` + strictTail, "create table c (k int, b int, primary key (k, b), foreign key (b) references b (k)" + strictTail, "create unique index cc on c (k)",
					`alter table "a a" add "table" int references c (k)`, `create index i on "a a" ("table")`, `create index "to" on "a a" ("table", k)`},
				[]string{"drop index i", `drop index "to"`, `alter table "a a" drop column "table"`, "drop table c", "drop table b", `drop table "a a"`}},
			{"a column without an index before one with", "drop table a", fmt.Sprintf(what, "b", "ALTER TABLE b DROP COLUMN a"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int references a (k)" + strictTail, "alter table a add b int references b (k)", "create index i on a (b)"},
				[]string{"alter table b drop column a", "drop table a", "drop table b"}},
		} {
			t.Run(c.name, func(t *testing.T) {
				p := newIndexPair(t, 0, c.setup...)
				_, err := p.i.c.Exec(t.Context(), c.refused)
				ns, ok := errors.AsType[*stmt.NotSupportedError](err)
				is.True(t, ok, fmt.Sprint(err))
				is.Equal(t, c.what, ns.What)
				for _, src := range c.rewrite {
					is.Equal(t, "", p.run(src).err, src)
				}
				is.Equal(t, "", p.i.state())
				p.everywhere("the drops")
			})
		}
	})
}
