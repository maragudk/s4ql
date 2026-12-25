package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

const strictTail = ") strict, without rowid"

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
						// The cache of the setup stays behind the log by all that follows.
						behind := p.i.path
						p.i.restart(true, engine.Options{})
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
						p.everywhere("the drop and the add")
						p.i.path = behind
						p.everywhere("the drop and the add, on a cache from before them")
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
	const (
		// The advice of the refusals that make the table again, and of the one of a column that a constraint
		// holds, after the constraint.
		dropAgain = "; in one transaction, read all rows, drop the table, create it without the column and the constraints that hold or reference it, insert the rows without its value, and create its other indexes again" +
			", and if a FOREIGN KEY of another table references this one, drop that table first and make it again last, in the same way, and without the FOREIGN KEY if it references the column, and if one references the table itself, insert all rows in one INSERT"
		dropRebuild = " of the table holds" + dropAgain
	)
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
		{"a unique index that another table references", []string{create + strictTail, "create unique index u on t (a)", "create index i on t (b)", rows, "create table d (k int primary key, a int references t (a)" + strictTail, "insert into d values (1, 20)"}, "alter table t drop a",
			"ALTER TABLE DROP COLUMN of the column a, which a FOREIGN KEY of d references" + dropAgain, "error in index u after drop column: no such column: a",
			[]string{"drop table d", "drop table t", "create table t (k int primary key, b int, c text" + strictTail, rebuilt, "create index i on t (b)", "create table d (k int primary key, a int" + strictTail, "insert into d values (1, 20)"}},
		{"a unique index that the table itself references", []string{create + strictTail, "create unique index u on t (a, b)", rows, "alter table t add d int", "create table e (k int primary key, a int, b int, foreign key (b, a) references t (b, a)" + strictTail, "drop table e", "create unique index v on t (a)", "alter table t add up int references t (a)", "update t set up = 10 where k = 2"}, "alter table t drop a",
			"ALTER TABLE DROP COLUMN of the column a, which a FOREIGN KEY of t references" + dropAgain, "error in index u after drop column: no such column: a",
			[]string{"drop table t", "create table t (k int primary key, b int, c text, d int, up int" + strictTail, "insert into t values (1, 100, 'x', null, null), (2, 200, 'y', null, 10), (3, null, null, null, null)"}},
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
				if src == "drop table t" {
					// SQLite counts the rows of a table that references itself, and s4ql does not.
					is.Equal(t, "", p.o.run(t, src).err)
					is.Equal(t, "", p.i.exec(src).err)
					p.o.setChanges(t, p.i.changes)
					continue
				}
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

	t.Run("should drop the tables of generated schemas with cycles of foreign keys by what each refusal says, statement by statement", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		rnd := rand.New(rand.NewPCG(1, 2))
		// advice is what the refusal says to do before the statement.
		advice := regexp.MustCompile("(?:; first break the cycle with (.*)|; drop ([^ ]*)(?: and .*)? first, .*) \\(at offset [0-9]+\\)$")
		cycles, longest := 0, 0
		for range 60 {
			// Each table has an int key k, and unique int columns, on which later keys are.
			var names, columns, written []string
			gone := map[string]bool{}
			exec := func(src string) error {
				written = append(written, src)
				_, err := i.c.Exec(t.Context(), src)
				if table, ok := strings.CutPrefix(strings.ToLower(src), "drop table "); ok && err == nil {
					gone[table] = true
				}
				return err
			}
			run := func(src string) {
				is.NotError(t, exec(src), strings.Join(written, "; "))
			}
			reference := func() string {
				if len(columns) == 0 || rnd.IntN(4) == 0 {
					return ""
				}
				// The newest ones, so that the keys make long paths.
				return " references " + columns[len(columns)-1-rnd.IntN(min(len(columns), 4))]
			}
			unique := func(table, column string) {
				if rnd.IntN(3) > 0 {
					run(fmt.Sprintf("create unique index u_%[1]v_%[2]v on %[1]v (%[2]v)", table, column))
					columns = append(columns, fmt.Sprintf("%v (%v)", table, column))
				}
			}
			for n := range 3 + rnd.IntN(4) {
				table := fmt.Sprintf("t%v", n)
				run(fmt.Sprintf("create table %v (k int primary key%v, a int%v, b int%v"+strictTail, table, reference(), reference(), reference()))
				names = append(names, table)
				columns = append(columns, table+" (k)")
				unique(table, "a")
				for j := range rnd.IntN(3) {
					on, column := names[rnd.IntN(len(names))], fmt.Sprintf("c%v%v", n, j)
					run(fmt.Sprintf("alter table %v add %v int%v", on, column, reference()))
					unique(on, column)
				}
			}
			var drop func(table string, depth int)
			drop = func(table string, depth int) {
				is.True(t, depth < 20, strings.Join(written, "; "))
				err := exec("drop table " + table)
				if err == nil {
					return
				}
				said := advice.FindStringSubmatch(err.Error())
				is.True(t, said != nil, err.Error()+": "+strings.Join(written, "; "))
				if said[1] == "" {
					drop(said[2], depth+1)
				} else {
					cycles++
					statements := strings.Split(said[1], " and then ")
					longest = max(longest, len(statements))
					for _, s := range statements {
						run(s)
					}
				}
				if !gone[table] {
					drop(table, depth+1)
				}
			}
			for _, n := range rnd.Perm(len(names)) {
				if !gone[names[n]] {
					drop(names[n], 0)
				}
			}
		}
		t.Logf("%v cycles, the longest advice of %v statements", cycles, longest)
		is.True(t, cycles > 20, fmt.Sprint(cycles))
		is.True(t, longest > 5, fmt.Sprint(longest))
	})

	t.Run("should name each table once to break a cycle of foreign keys, with two keys from each of 40 tables to the one before", func(t *testing.T) {
		p := newIndexPair(t, 0, "create table a (id int primary key"+strictTail, "create table b (x int primary key references a (id)"+strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)",
			"create table c0 (k int primary key references a (y)"+strictTail)
		first := []string{"DROP TABLE c0", "DROP INDEX u", "ALTER TABLE a DROP COLUMN y"}
		for i := 1; i <= 40; i++ {
			is.Equal(t, "", p.run(fmt.Sprintf("create table c%v (k int primary key, x int, y int, foreign key (x) references c%v (k), foreign key (y) references c%v (k)"+strictTail, i, i-1, i-1)).err)
			first = slices.Insert(first, 0, fmt.Sprintf("DROP TABLE c%v", i))
		}
		_, err := p.i.c.Exec(t.Context(), "drop table a")
		is.True(t, strings.HasSuffix(err.Error(), "; first break the cycle with "+strings.Join(first, " and then ")+" (at offset 11)"), err.Error())
	})

	t.Run("should give SQLite's error in a read-only transaction for a column that an index or a foreign key holds, and refuse one that a UNIQUE holds", func(t *testing.T) {
		p := newIndexPair(t, 0, parent, "create table t (k int primary key, a int, b int, c int, d int unique, foreign key (b) references p (x)"+strictTail,
			"create unique index u on t (a)", "create index i on t (c)", "create table d (k int primary key references t (a)"+strictTail)
		p.begin(true)
		for _, column := range []string{"a", "b", "c"} {
			is.Equal(t, "8/8: attempt to write a readonly database", p.run("alter table t drop "+column).err, column)
		}
		_, err := p.i.c.Exec(t.Context(), "alter table t drop d")
		ns, ok := errors.AsType[*stmt.NotSupportedError](err)
		is.True(t, ok, fmt.Sprint(err))
		is.Equal(t, "ALTER TABLE DROP COLUMN of the column d, which a UNIQUE"+dropRebuild, ns.What)
		p.end(true, true)
	})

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
			{"three tables, a column with an index, and names that need quotes", `drop table "a a"`, fmt.Sprintf(what, "b", `DROP INDEX i and then DROP INDEX "to" and then ALTER TABLE "a a" DROP COLUMN "table"`),
				[]string{`create table "a a" (k int primary key` + strictTail, `create table b (k int primary key references "a a" (k)` + strictTail, "create table c (k int, b int, primary key (k, b), foreign key (b) references b (k)" + strictTail, "create unique index cc on c (k)",
					`alter table "a a" add "table" int references c (k)`, `create index i on "a a" ("table")`, `create index "to" on "a a" ("table", k)`},
				[]string{"drop index i", `drop index "to"`, `alter table "a a" drop column "table"`, "drop table c", "drop table b", `drop table "a a"`}},
			{"a column without an index before one with", "drop table a", fmt.Sprintf(what, "b", "ALTER TABLE b DROP COLUMN a"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int references a (k)" + strictTail, "alter table a add b int references b (k)", "create index i on a (b)"},
				[]string{"alter table b drop column a", "drop table a", "drop table b"}},
			{"a column with a unique index that a key of another table references", "drop table a", strings.Replace(fmt.Sprintf(what, "b and c", "ALTER TABLE c DROP COLUMN z and then DROP INDEX u and then ALTER TABLE a DROP COLUMN y"), " does", " do", 1),
				[]string{"create table a (id int primary key" + strictTail, "create table b (x int primary key references a (id)" + strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)", "create table c (k int primary key, z int references a (y)" + strictTail},
				[]string{"alter table c drop column z", "drop index u", "alter table a drop column y", "drop table c", "drop table b", "drop table a"}},
			{"a column with a unique index that a key of two columns and a key of the table itself reference", "drop table a", strings.Replace(fmt.Sprintf(what, "b and c", "ALTER TABLE a DROP COLUMN up and then DROP TABLE c and then DROP INDEX u and then DROP INDEX v and then ALTER TABLE a DROP COLUMN y"), " does", " do", 1),
				[]string{"create table a (id int primary key" + strictTail, "create table b (x int primary key references a (id)" + strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)", "create unique index v on a (y, id)",
					"create table c (k int primary key, z int, w int, foreign key (z, w) references a (y, id)" + strictTail, "alter table a add up int references a (y)"},
				[]string{"alter table a drop column up", "drop table c", "drop index u", "drop index v", "alter table a drop column y", "drop table b", "drop table a"}},
			{"a column that the key of a table references, which another table references", "drop table a", strings.Replace(fmt.Sprintf(what, "b and c", "DROP TABLE d and then DROP TABLE c and then DROP INDEX u and then ALTER TABLE a DROP COLUMN y"), " does", " do", 1),
				[]string{"create table a (id int primary key" + strictTail, "create table b (x int primary key references a (id)" + strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)",
					"create table c (k int primary key references a (y)" + strictTail, "create table d (k int primary key references c (k)" + strictTail},
				[]string{"drop table d", "drop table c", "drop index u", "alter table a drop column y", "drop table b", "drop table a"}},
			{"two keys on columns that can both be dropped, of which one references the table", "drop table a", fmt.Sprintf(what, "b", "ALTER TABLE b DROP COLUMN a"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int references a (k)" + strictTail, "alter table a add b int references b (k)"},
				[]string{"alter table b drop column a", "drop table a", "drop table b"}},
			{"a table whose key references the column, with a key to another one that has to go too", "drop table a", strings.Replace(fmt.Sprintf(what, "b and c and d", "ALTER TABLE d DROP COLUMN w and then DROP TABLE c and then DROP TABLE d and then DROP INDEX u and then ALTER TABLE a DROP COLUMN y"), " does", " do", 1),
				[]string{"create table a (id int primary key" + strictTail, "create table b (x int primary key references a (id)" + strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)",
					"create table c (k int primary key references a (y)" + strictTail, "create table d (k int primary key references a (y), w int references c (k)" + strictTail},
				[]string{"alter table d drop column w", "drop table c", "drop table d", "drop index u", "alter table a drop column y", "drop table b", "drop table a"}},
			{"a column of the table itself, where the one that references it takes the drop of a third table", "drop table a", fmt.Sprintf(what, "b", "ALTER TABLE a DROP COLUMN b"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int references a (k)" + strictTail, "create unique index u on b (a)",
					"create table c (k int primary key references b (a)" + strictTail, "alter table a add b int references b (k)"},
				[]string{"alter table a drop column b", "drop table c", "drop table b", "drop table a"}},
			{"two ways that both take the drop of another table", "drop table a", fmt.Sprintf(what, "c", "DROP TABLE f and then DROP INDEX ca and then ALTER TABLE c DROP COLUMN a"),
				[]string{"create table c (k int primary key" + strictTail, "create table b (k int primary key, c int references c (k)" + strictTail, "create unique index bc on b (c)",
					"create table a (k int primary key references b (k)" + strictTail, "alter table c add a int references a (k)", "create unique index ca on c (a)",
					"create table e (k int primary key references b (c)" + strictTail, "create table f (k int primary key references c (a)" + strictTail},
				[]string{"drop table f", "drop index ca", "alter table c drop column a", "drop table a", "drop table e", "drop table b", "drop table c"}},
			{"a column of the table itself with more indexes than the statements that drop a third table", "drop table a", fmt.Sprintf(what, "b", "DROP INDEX i1 and then DROP INDEX i2 and then DROP INDEX i3 and then ALTER TABLE a DROP COLUMN b"),
				[]string{"create table a (k int primary key" + strictTail, "create table b (k int primary key, a int references a (k)" + strictTail, "create unique index u on b (a)",
					"create table c (k int primary key references b (a)" + strictTail, "alter table a add b int references b (k)", "create index i1 on a (b)", "create index i2 on a (b, k)", "create index i3 on a (b desc)"},
				[]string{"drop index i1", "drop index i2", "drop index i3", "alter table a drop column b", "drop table c", "drop table b", "drop table a"}},
			{"an index that holds two of the columns", "drop table a", fmt.Sprintf(what, "b", "DROP INDEX iz and then ALTER TABLE a DROP COLUMN z and then DROP INDEX u and then ALTER TABLE a DROP COLUMN y"),
				[]string{"create table a (id int primary key" + strictTail, "create table b (x int primary key references a (id)" + strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)",
					"alter table a add z int references a (y)", "create index iz on a (z, y)"},
				[]string{"drop index iz", "alter table a drop column z", "drop index u", "alter table a drop column y", "drop table b", "drop table a"}},
			{"a table with two keys on the column, one of them in its primary key", "drop table a", strings.Replace(fmt.Sprintf(what, "b and c", "ALTER TABLE c DROP COLUMN w and then DROP TABLE c and then DROP INDEX u and then ALTER TABLE a DROP COLUMN y"), " does", " do", 1),
				[]string{"create table a (id int primary key" + strictTail, "create table b (x int primary key references a (id)" + strictTail, "alter table a add y int references b (x)", "create unique index u on a (y)",
					"create table c (k int primary key references a (y), w int references a (y)" + strictTail},
				[]string{"alter table c drop column w", "drop table c", "drop index u", "alter table a drop column y", "drop table b", "drop table a"}},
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

// dropState of the table of the name in o, for [stmttest.RuleOfDrop], in a read-only transaction if readOnly:
// its statement and those of its indexes, as SQLite keeps them.
func (o *oracle) dropState(t testing.TB, table stmt.Name, readOnly bool) stmttest.DropState {
	t.Helper()
	st := stmttest.DropState{ReadOnly: readOnly}
	name, _ := o.columns(t, table.Value)
	if name == "" {
		return st
	}
	for _, child := range o.rawRows(t, "select distinct m.name from sqlite_schema m, pragma_foreign_key_list(m.name) f where m.type = 'table' and f.\"table\" = ? collate nocase", name) {
		s, err := stmt.Check(o.rawRows(t, "select sql from sqlite_schema where type = 'table' and name = ?", child[0])[0][0].(string))
		is.NotError(t, err)
		st.Children = append(st.Children, s.(*stmt.CreateTable))
	}
	for _, text := range o.rawRows(t, "select sql from sqlite_schema where tbl_name = ? and sql is not null order by type = 'index', rowid", name) {
		s, err := stmt.Check(text[0].(string))
		is.NotError(t, err, text[0])
		switch s := s.(type) {
		case *stmt.CreateTable:
			st.Create = s
		case *stmt.CreateIndex:
			st.Indexes = append(st.Indexes, s)
		}
	}
	st.Rows = o.hasRows(t, name)
	return st
}

// judgeDrop runs s, an ALTER TABLE DROP COLUMN of the text src, on the database of o, in a read-only
// transaction if readOnly, and compares the engine's answer got and the event of the statement with
// [stmttest.RuleOfDrop] and with SQLite. An answer that is not known is of a statement of the log, which
// succeeded. SQLite must fail where s4ql refuses the statement, with the error that the rule gives. It counts
// with count what the statement reached, and gives the rows that the table holds after it, in the order of its
// key, or nil, and what is wrong, or "".
func judgeDrop(t testing.TB, o *oracle, src string, s *stmt.DropColumn, known bool, got answer, event map[string]string, readOnly bool, count func(string)) (rows []string, failure string) {
	t.Helper()
	fail := func(format string, args ...any) ([]string, string) {
		return nil, fmt.Sprintf("%q: %v", src, fmt.Sprintf(format, args...))
	}
	st := o.dropState(t, s.Table, readOnly)
	rule := stmttest.RuleOfDrop(s, st)
	ruled, held, outcome := answer{}, "", "ok"
	coded := func(err string) string {
		// The extended code of each of the errors is its code.
		code, _, _ := strings.Cut(err, ": ")
		return code + "/" + err
	}
	switch {
	case rule.Refusal != "":
		ruled, held, outcome = answer{err: "not supported", message: rule.Refusal}, coded(rule.Held), "not_supported"
	case rule.Err != "":
		ruled, outcome = answer{err: coded(rule.Err)}, "sqlite_error"
	}
	var before []string
	order := ""
	if ruled.err == "" {
		var left []string
		_, columns := o.columns(t, s.Table.Value)
		for i, c := range columns {
			if i != rule.Position {
				left = append(left, stmttest.Quote(c.Name))
			}
			if c.PrimaryKey {
				order += ", " + stmttest.Quote(c.Name)
			}
		}
		order = " from " + stmttest.Quote(s.Table.Value) + " order by " + order[2:]
		read := o.unlimited(t, "select "+strings.Join(left, ", ")+order)
		is.Equal(t, "", read.err)
		before = read.rows
	}
	want := o.run(t, src)
	if ruled.err == "" && want.err == tooBig && (!known || got.err == tooBig) {
		// A row is longer than the limit once it holds the defaults of the columns that were added after it.
		count("fails: a row that is too big")
		return nil, ""
	}
	switch {
	case !known && ruled.err != "":
		return fail("the drop is in the log, and the rules give %v (%v)", ruled.err, ruled.message)
	case !known:
	case got.err != ruled.err || !strings.Contains(got.message, ruled.message):
		return fail("the engine gives %v (%q), and the rules %v (%q)", got, got.message, ruled, ruled.message)
	case event == nil:
		return fail("the statement logs no event")
	case event[engine.AttrKind] != "drop_column" || event[engine.AttrTable] != s.Table.Value || event[engine.AttrOutcome] != outcome:
		return fail("the event of the statement is %v, and its outcome %v", event, outcome)
	}
	switch {
	case held != "" && want.err != held:
		return fail("the rules give SQLite the error %v for a column that is held, and SQLite gives %v", held, want)
	case held == "" && want.err != ruled.err:
		return fail("the rules give %v, and SQLite %v", ruled, want)
	}
	if known && rule.Err != "" {
		if se := o.prepare(t, src); se != nil && got.offset != se.Offset {
			return fail("the engine gives %v at the offset %v, and SQLite at %v", got, got.offset, se.Offset)
		}
	}
	rule.Kinds(count)
	if ruled.err != "" {
		return nil, ""
	}
	if after := o.unlimited(t, "select *"+order); after.err != "" || !slices.Equal(before, after.rows) {
		return fail("SQLite holds the rows %v, and by the rules it holds %v", after, before)
	}
	return append([]string{}, before...), ""
}

// checkDropColumn runs the call c of s on both instances of the pair and in SQLite, as [judgeDrop] says, and
// compares the rows of the table in each instance after it with those of the rules.
func (p *pair) checkDropColumn(c stmttest.Call, s *stmt.DropColumn) string {
	t := p.t
	t.Helper()
	count := func(string) {}
	if p.drops || p.adds {
		count = func(kind string) { p.count("alterdrop: " + kind) }
	}
	_, columns := p.o.columns(t, s.Table.Value)
	for _, column := range columns {
		if (stmt.Name{Value: column.Name}).Fold() == s.Column.Fold() {
			p.dropping = column.Type
		}
	}
	got, event, instances, failure := p.runOnSchema(c, "drop_column", s.Table.Value)
	if failure != "" {
		return failure
	}
	if kind, failure := checkArguments(c, got); kind != "" {
		return failure
	}
	rows, failure := judgeDrop(t, p.o, c.Src, s, true, got, event, p.readOnly, count)
	if failure != "" {
		return failure
	}
	if got.err == "not supported" {
		p.y.excused("a column that a constraint or an index holds, which SQLite does not drop either, checked against s4ql's rule")
	} else {
		p.y.compared()
	}
	if c.Follows != "" && got.err == "" {
		count("advice followed: " + c.Follows)
	}
	return p.afterSchema(c, s.Table.Value, got, rows, instances)
}

// dropsColumns sets the pair up for a sequence of the profile, if it is [stmttest.DropColumns].
func (p *pair) dropsColumns(profile *stmttest.Profile) {
	p.drops, p.freed = profile == stmttest.DropColumns, map[string]string{}
}

// dropReached counts with count what the statement of the call c, which succeeded, reached with the columns
// that the sequence dropped: freed holds the type of each, by the names of its table and of itself, and those
// that were added again, with the type before.
func (p *pair) dropReached(c stmttest.Call, count func(kind string)) {
	key := func(table, column stmt.Name) string { return table.Fold() + "." + column.Fold() }
	switch s := stmtOf(c.Src).(type) {
	case *stmt.DropColumn:
		p.freed[key(s.Table, s.Column)] = p.dropping
	case *stmt.AddColumn:
		if before, ok := p.freed[key(s.Table, s.Column.Name)]; ok {
			count("added again: a column of " + map[bool]string{true: "the same type", false: "another type"}[strings.EqualFold(before, s.Column.Type.String())] + map[bool]string{true: " with a default", false: " without a default"}[s.Column.Default.Value != nil])
		}
	case *stmt.DropTable:
		for k := range p.freed {
			if strings.HasPrefix(k, s.Table.Fold()+".") {
				delete(p.freed, k)
			}
		}
	}
}

// dropColumn runs s, of the text src, on the database of o, as [judgeDrop] says, and checks the answer of the
// attempt a, as [run.addColumn] does.
func (r *run) dropColumn(o *oracle, a *attempt, s *stmt.DropColumn, src string, readOnly bool, where string) string {
	r.t.Helper()
	if a == nil || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused {
		_, failure := judgeDrop(r.t, o, src, s, false, answer{}, nil, readOnly, func(string) {})
		return failure
	}
	r.mu.Lock()
	event := a.event
	r.mu.Unlock()
	_, failure := judgeDrop(r.t, o, src, s, true, a.answer, event, readOnly, func(kind string) { r.event("alterdrop: " + kind) })
	if failure == "" {
		r.event("columns dropped " + where + ", judged by the rules")
		if a.call.Follows != "" && a.state == succeeded {
			r.event("alterdrop: advice followed: " + a.call.Follows)
		}
	}
	return failure
}

// withoutColumn gives the table t without the column that dc drops, or nil where the log is wrong: for no table,
// for a column that it does not have, and for one of its primary key.
func withoutColumn(t *s4qlpb.CreateTable, dc *s4qlpb.DropColumn) *s4qlpb.CreateTable {
	at := dc.GetColumn()
	if t == nil || int(at) >= len(t.GetColumns()) || slices.Contains(t.GetPrimaryKey(), at) {
		return nil
	}
	t = proto.CloneOf(t)
	t.SetColumns(slices.Delete(t.GetColumns(), int(at), int(at)+1))
	moved := func(positions []uint32) []uint32 {
		for i, p := range positions {
			if p > at {
				positions[i]--
			}
		}
		return positions
	}
	t.SetPrimaryKey(moved(t.GetPrimaryKey()))
	for _, u := range t.GetUnique() {
		u.SetColumns(moved(u.GetColumns()))
	}
	t.SetForeignKeys(slices.DeleteFunc(t.GetForeignKeys(), func(k *s4qlpb.ForeignKey) bool { return slices.Contains(k.GetColumns(), at) }))
	for _, k := range t.GetForeignKeys() {
		k.SetColumns(moved(k.GetColumns()))
	}
	return t
}
