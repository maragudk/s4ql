package stmttest_test

import (
	"fmt"
	"slices"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

// dropTables are the tables on which [TestRuleOfDrop] drops each column, each with its indexes.
var dropTables = [][]string{
	{"create table t (k int primary key, a int, b text not null default 'b') strict, without rowid"},
	{"create table t (a int, k int, b int, primary key (k)) strict, without rowid"},
	{"create table t (a int, l text, k int, primary key (k, L)) strict, without rowid"},
	{"create table t (k int primary key, a int unique, b int) strict, without rowid", "create index i on t (A)"},
	{"create table t (k int primary key, a int, b int, unique (A, b), foreign key (B) references p (k)) strict, without rowid"},
	{"create table t (k int primary key, a int, b int, foreign key (B) references p (k), unique (a, b)) strict, without rowid", "create index i on t (b)"},
	{"create table t (k int primary key, a int references p (k) on delete cascade, b int references t (k)) strict, without rowid"},
	{`create table t (k int primary key, "a" int, b int) strict, without rowid`, "create index i on t (b, A)", `create index "my i" on t ("a" desc)`},
	{`create table t (k int primary key, "a" int, b int, unique (b, "a"), foreign key ("b") references p (k)) strict, without rowid`},
	{`create table t (k int primary key, "a" int, b int, foreign key ("a") references p (k), foreign key ("b") references p (k)) strict, without rowid`, `create index "my i" on t (k, "a" desc)`},
	{`create table t (k int primary key, "a" int, b int) strict, without rowid`, `create index "my i" on t (k, "a" desc)`},
	{"create table t (k int primary key, a int unique references p (k), b int) strict, without rowid"},
}

func TestRuleOfDrop(t *testing.T) {
	t.Run("should give SQLite's error, that of a column that is held, or the position of the column that SQLite drops, for each column of each table, in each transaction", func(t *testing.T) {
		seen := map[string]int{}
		for _, setup := range dropTables {
			for _, column := range []string{"k", "l", "a", `"A"`, "b", `"no ""such"""`, "rowid"} {
				for _, table := range []string{"T", "nope"} {
					for _, readOnly := range []bool{false, true} {
						c, err := sqlite.Open(":memory:")
						is.NotError(t, err)
						is.NotError(t, c.Exec("create table p (k int primary key) strict, without rowid"))
						var st stmttest.DropState
						for i, src := range setup {
							is.NotError(t, c.Exec(src), src)
							s, err := stmt.Check(src)
							is.NotError(t, err, src)
							if i == 0 {
								st.Create = s.(*stmt.CreateTable)
							} else {
								st.Indexes = append(st.Indexes, s.(*stmt.CreateIndex))
							}
						}
						if table == "nope" {
							st = stmttest.DropState{}
						}
						st.ReadOnly = readOnly
						is.NotError(t, c.Exec("pragma query_only = "+fmt.Sprint(readOnly)))

						src := "alter table " + table + " drop column " + column
						s, err := stmt.Check(src)
						is.NotError(t, err, src)
						r := stmttest.RuleOfDrop(s.(*stmt.DropColumn), st)
						got := ""
						if err := c.Exec(src); err != nil {
							se, ok := err.(*sqlite.Error)
							is.True(t, ok, src)
							got = fmt.Sprint(int(se.Code), ": ", se.Message)
						}
						what := fmt.Sprint(setup, src, ", read-only: ", readOnly)
						is.Equal(t, got, r.Err+r.Held, what)
						is.Equal(t, r.Held != "", r.Refusal != "", what)
						r.Kinds(func(kind string) { seen[kind]++ })
						if got == "" {
							names := func() (names []string) {
								q, err := c.Prepare("select name from pragma_table_info('t') order by cid")
								is.NotError(t, err)
								defer func() { is.NotError(t, q.Finalize()) }()
								for {
									ok, err := q.Step()
									is.NotError(t, err)
									if !ok {
										return names
									}
									names = append(names, q.ColumnText(0))
								}
							}()
							var want []string
							for i, column := range st.Create.Columns {
								if i != r.Position {
									want = append(want, column.Name.Value)
								}
							}
							is.True(t, slices.Equal(want, names), what)
						}
						is.NotError(t, c.Close())
					}
				}
			}
		}
		for _, kind := range []string{
			"fails: no such table", "fails: no such column", "fails: column of the primary key", "fails: read-only transaction",
			"refused: column that a UNIQUE of the table holds", "refused: column that a FOREIGN KEY of the table holds",
			"refused: column that one index holds", "refused: column that several indexes hold",
			"dropped: the first column, on a table without rows", "dropped: a column in the middle, on a table without rows",
			"dropped: the last column, on a table without rows", "dropped: the only column besides the key, on a table without rows",
			"dropped: a column in the middle, with its foreign key, on a table without rows",
		} {
			is.True(t, seen[kind] > 0, kind)
		}
	})

	t.Run("should refuse a column that is held with the statements to write first", func(t *testing.T) {
		for src, want := range map[string]string{
			"create table t (k int primary key, a int unique) strict, without rowid":                                               "ALTER TABLE DROP COLUMN of the column a, which a UNIQUE of the table holds; in one transaction, read all rows, drop the table, create it without the column",
			"create table t (k int primary key, a int, foreign key (a) references p (k)) strict, without rowid":                    "ALTER TABLE DROP COLUMN of the column a, which a FOREIGN KEY of the table holds; in one transaction, read all rows, drop the table, create it without the column",
			"create table t (k int primary key, a int) strict, without rowid":                                                      "ALTER TABLE DROP COLUMN of the column a, which an index holds; first write DROP INDEX i and DROP INDEX j",
			"create table t (k int primary key, a int, b int, foreign key (a) references p (k), unique (a)) strict, without rowid": "ALTER TABLE DROP COLUMN of the column a, which a UNIQUE of the table holds; in one transaction, read all rows, drop the table, create it without the column",
		} {
			create, err := stmt.Check(src)
			is.NotError(t, err, src)
			st := stmttest.DropState{Create: create.(*stmt.CreateTable)}
			for _, src := range []string{"create index i on t (a)", "create index j on t (k, a)"} {
				ix, err := stmt.Check(src)
				is.NotError(t, err)
				st.Indexes = append(st.Indexes, ix.(*stmt.CreateIndex))
			}
			drop, err := stmt.Check("alter table t drop A")
			is.NotError(t, err)
			is.Equal(t, want, stmttest.RuleOfDrop(drop.(*stmt.DropColumn), st).Refusal, src)
		}
	})

	t.Run("should refuse a column that a foreign key references by an index with the way to make the table again, and not in a read-only transaction", func(t *testing.T) {
		check := func(src string) stmt.Statement {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			return s
		}
		st := stmttest.DropState{Create: check("create table T (k int primary key, a int, b int) strict, without rowid").(*stmt.CreateTable),
			Indexes: []*stmt.CreateIndex{check("create unique index u on t (a, b)").(*stmt.CreateIndex)}}
		for _, src := range []string{"create table c (k int primary key, x int references t (b)) strict, without rowid", "create table e (k int primary key, x int, y int, foreign key (x, y) references t (b, A)) strict, without rowid",
			"create table D (k int primary key, x int references t (a)) strict, without rowid"} {
			st.Children = append(st.Children, check(src).(*stmt.CreateTable))
		}
		drop := check("alter table t drop a").(*stmt.DropColumn)
		r := stmttest.RuleOfDrop(drop, st)
		is.Equal(t, "ALTER TABLE DROP COLUMN of the column a, which a FOREIGN KEY of D references; in one transaction, read all rows, drop the table, create it without the column", r.Refusal)
		is.Equal(t, "1: error in index u after drop column: no such column: a", r.Held)
		st.ReadOnly = true
		is.Equal(t, "ALTER TABLE DROP COLUMN of the column a, which an index holds; first write DROP INDEX u", stmttest.RuleOfDrop(drop, st).Refusal)
	})
}
