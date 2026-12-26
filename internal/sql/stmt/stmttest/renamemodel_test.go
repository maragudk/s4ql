package stmttest_test

import (
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestRuleOfRename(t *testing.T) {
	setup := []string{
		"create table T (k int primary key, a int, B text, c int) strict, without rowid",
		"create index Ta on t (a)",
		"create table u (k int primary key) strict, without rowid",
	}

	// ruled gives the rule of the text src on the tables of the setup, which it also runs in SQLite and compares.
	ruled := func(t *testing.T, src string, readOnly bool) stmttest.RenameRule {
		t.Helper()
		c, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		for _, src := range append(setup[:3:3], "pragma query_only = "+fmt.Sprint(readOnly)) {
			is.NotError(t, c.Exec(src))
		}
		s, err := stmt.Check(src)
		is.NotError(t, err, src)
		st := stmttest.RenameState{Table: "T", Taken: []string{"T", "Ta", "u"}, ReadOnly: readOnly}
		for _, name := range []string{"k", "a", "B", "c"} {
			st.Columns = append(st.Columns, stmttest.RenamedColumn{Name: name})
		}
		if table := s.(interface{ Bounds() stmt.Span }); src[table.Bounds().Start+len("alter table ")] == 'n' {
			st.Table, st.Columns = "", nil
		}
		r := stmttest.RuleOfRename(s, st)
		got := ""
		if err := c.Exec(src); err != nil {
			se, ok := err.(*sqlite.Error)
			is.True(t, ok, src)
			got = fmt.Sprint(int(se.Code), ": ", se.Message)
		}
		is.Equal(t, got, r.Err, fmt.Sprint(src, ", read-only: ", readOnly))
		if got != "" {
			return r
		}
		q, err := c.Prepare("select name from sqlite_schema where type = 'table' and name != 'u' union all select c.name from sqlite_schema t, pragma_table_info(t.name) c where t.name != 'u' and t.type = 'table'")
		is.NotError(t, err)
		var names []string
		for {
			ok, err := q.Step()
			is.NotError(t, err)
			if !ok {
				break
			}
			names = append(names, q.ColumnText(0))
		}
		is.NotError(t, q.Finalize())
		is.EqualSlice(t, append([]string{r.Table}, r.Columns...), names)
		return r
	}

	t.Run("should give SQLite's error, or the names after it, for each rename of a column and of a table, in each transaction", func(t *testing.T) {
		for _, from := range []string{"k", "A", `"b"`, "c", "z", `"z ""1"`} {
			for _, to := range []string{"k", "K", "a", "b", "B", `"b"`, "c", "z", `"z ""1"`, `"select"`} {
				for _, table := range []string{"t", `"T"`, "nope"} {
					for _, readOnly := range []bool{false, true} {
						ruled(t, "alter table "+table+" rename column "+from+" to "+to, readOnly)
					}
				}
			}
		}
		for _, to := range []string{"t", "T", "u", "U", "ta", "TA", "v", `"v ""1"`, "k"} {
			for _, table := range []string{"t", `"T"`, "nope"} {
				for _, readOnly := range []bool{false, true} {
					ruled(t, "alter table "+table+" rename to "+to, readOnly)
				}
			}
		}
	})

	t.Run("should name what a statement renames, and how it ends", func(t *testing.T) {
		for src, want := range map[string]string{
			"alter table t rename a to d":    "column: renamed",
			"alter table t rename a to A":    "column: renamed to another case",
			"alter table t rename a to a":    "column: given the name that it has",
			"alter table t rename a to b":    "column: duplicate column name",
			"alter table t rename z to b":    "column: no such column",
			"alter table t rename to v":      "table: renamed",
			"alter table t rename to T":      "table: there is already another table or index with this name",
			"alter table nope rename to v":   "table: no such table",
			"alter table nope rename a to v": "column: no such table",
		} {
			is.Equal(t, want, ruled(t, src, false).Kind, src)
		}
		s, err := stmt.Check("alter table t rename a to d")
		is.NotError(t, err)
		is.Equal(t, "column of the key, with a default: renamed", stmttest.RuleOfRename(s, stmttest.RenameState{Table: "t", Columns: []stmttest.RenamedColumn{{Name: "a", Roles: []string{"of the key", "with a default"}}}}).Kind)
		s, err = stmt.Check("alter table t rename to d")
		is.NotError(t, err)
		is.Equal(t, "table that references and is referenced: renamed", stmttest.RuleOfRename(s, stmttest.RenameState{Table: "t", References: true, Referenced: true}).Kind)
	})
}
