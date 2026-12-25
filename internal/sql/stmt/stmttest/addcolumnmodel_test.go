package stmttest_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestRuleOfAdd(t *testing.T) {
	t.Run("should give SQLite's error, or that it adds the column, for each column on a table with rows, on one without, and on none, in each transaction", func(t *testing.T) {
		columns := []string{"c int", "c int not null", `"A" int`, `K text default (q)`, "a int primary key not null", "c text default (q) primary key", "c int default (a) not null", "c blob default x'00' primary key"}
		for _, dflt := range []string{"null", "(null)", "7", "(7)", "(3 + 4)"} {
			columns = append(columns, "c int default "+dflt, "c int not null default "+dflt)
		}
		columns = append(columns, "c text default current_timestamp", "c text not null default ''", "c real default -0.5", "c blob default (randomblob(4)) not null")
		for _, add := range columns {
			for _, table := range []string{"T", "e", "nope"} {
				for _, readOnly := range []bool{false, true} {
					c, err := sqlite.Open(":memory:")
					is.NotError(t, err)
					for _, src := range []string{"create table t (k int primary key, a int) strict, without rowid", "insert into t values (1, 2)", "create table e (k int primary key, a int) strict, without rowid", "pragma query_only = " + fmt.Sprint(readOnly)} {
						is.NotError(t, c.Exec(src))
					}
					src := "alter table " + table + " add column " + add
					s, err := stmt.Check(src)
					is.NotError(t, err, src)
					st := stmttest.AddState{Table: strings.ToLower(table), Columns: []string{"k", "a"}, Rows: table == "T", ReadOnly: readOnly}
					if table == "nope" {
						st = stmttest.AddState{ReadOnly: readOnly}
					}
					r := stmttest.RuleOfAdd(s.(*stmt.AddColumn), st)
					got := ""
					if err := c.Exec(src); err != nil {
						se, ok := err.(*sqlite.Error)
						is.True(t, ok, src)
						got = fmt.Sprint(int(se.Code), ": ", se.Message)
					}
					is.Equal(t, got, r.Err, fmt.Sprint(src, ", read-only: ", readOnly))
					is.Equal(t, "", r.Refusal, src)
					is.NotError(t, c.Close())
				}
			}
		}
	})

	t.Run("should give the value of the older rows, NULL for a column without a default, and none for a table without rows", func(t *testing.T) {
		for add, want := range map[string]string{"c int": "stmt.Null{}", "c int default null": "stmt.Null{}", "c text not null default 'x'": `"x"`} {
			s, err := stmt.Check("alter table t add " + add)
			is.NotError(t, err)
			st := stmttest.AddState{Table: "t", Columns: []string{"k"}, Rows: true}
			is.Equal(t, want, fmt.Sprintf("%#v", stmttest.RuleOfAdd(s.(*stmt.AddColumn), st).Value), add)
			st.Rows = false
			is.True(t, stmttest.RuleOfAdd(s.(*stmt.AddColumn), st).Value == nil, add)
		}
	})

	t.Run("should refuse a column that only a table without rows takes where the transaction emptied the table, and take any other", func(t *testing.T) {
		for add, refused := range map[string]bool{
			"c int": false, "c int default 1": false, "c int not null default 1": false, "c int default null": false,
			"c int not null": true, "c int default null not null": true, "c int default (1 + 2)": true, "c text default current_date not null": true,
		} {
			s, err := stmt.Check("alter table t add " + add)
			is.NotError(t, err)
			r := stmttest.RuleOfAdd(s.(*stmt.AddColumn), stmttest.AddState{Table: "t", Columns: []string{"k"}, Emptied: true})
			is.Equal(t, "", r.Err, add)
			is.Equal(t, refused, strings.Contains(r.Refusal, "whose rows the transaction deleted"), add)
		}
	})

	t.Run("should refuse the 2,001st column before its name", func(t *testing.T) {
		s, err := stmt.Check("alter table T add a int")
		is.NotError(t, err)
		columns := slices.Repeat([]string{"a"}, 2000)
		is.Equal(t, "1: too many columns on sqlite_altertab_t", stmttest.RuleOfAdd(s.(*stmt.AddColumn), stmttest.AddState{Table: "t", Columns: columns}).Err)
		is.Equal(t, "1: duplicate column name: a", stmttest.RuleOfAdd(s.(*stmt.AddColumn), stmttest.AddState{Table: "t", Columns: columns[1:]}).Err)
	})
}

func TestAddRule_Kinds(t *testing.T) {
	kindOf := func(add string, st stmttest.AddState) string {
		s, err := stmt.Check("alter table t add " + add)
		is.NotError(t, err)
		var kinds []string
		stmttest.RuleOfAdd(s.(*stmt.AddColumn), st).Kinds(func(kind string) { kinds = append(kinds, kind) })
		is.Equal(t, 1, len(kinds))
		return kinds[0]
	}
	st := stmttest.AddState{Table: "t", Columns: []string{"k"}, Rows: true}
	is.Equal(t, "column with a default of integer and NOT NULL, on a table with rows: added", kindOf("c int not null default 1", st))
	is.Equal(t, "column with an expression for a default, on a table with rows: Cannot add a column with non-constant default", kindOf("c int default (1 + 1)", st))
	is.Equal(t, "column with a default of a column, on a table with rows: default value is not constant", kindOf("c int default (k)", st))
	is.Equal(t, "column without a default, on a table with rows: duplicate column name", kindOf("K int", st))
	is.Equal(t, "column without a default, on no table: no such table", kindOf("c int", stmttest.AddState{}))
	is.Equal(t, "column without a default and NOT NULL, on a table without rows: refused, since the transaction emptied the table", kindOf("c int not null", stmttest.AddState{Table: "t", Emptied: true}))
}
