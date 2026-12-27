package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// cascading is a schema with the tables p, c, whose p references p (k) and cascades, d, whose c references c (p) and
// cascades, and u, whose p references p (k) and does not.
type cascading struct{}

func (cascading) Columns(name string) (string, []stmttest.TableColumn) {
	name = strings.ToLower(name)
	second := map[string]string{"p": "x", "c": "p", "d": "c", "u": "p"}[name]
	if second == "" {
		return "", nil
	}
	return name, []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: second, Type: "INT"}}
}

func (cascading) UniqueSets(string, []stmttest.TableColumn) []stmttest.UniqueSet { return nil }

func (cascading) IndexTable(string) string { return "" }

func (cascading) Keys() []stmttest.TableKey {
	return []stmttest.TableKey{
		{Child: "c", Columns: []int{1}, Parent: "p", ParentColumns: []int{0}, OnUpdate: stmt.UpdateCascade},
		{Child: "d", Columns: []int{1}, Parent: "c", ParentColumns: []int{1}, OnUpdate: stmt.UpdateCascade},
		{Child: "u", Columns: []int{1}, Parent: "p", ParentColumns: []int{0}},
	}
}

func TestCascadeRefusals(t *testing.T) {
	for _, test := range []struct {
		name, src string
		refused   bool
	}{
		{"should refuse a correlated subquery of a table that a cascade changes", "update p set k = (select max(k) from C where p = p.k)", true},
		{"should refuse one of a table that a cascade of a cascade changes", "update p set k = (select max(k) from d where c = p.k)", true},
		{"should take one that is not correlated", "update p set k = (select max(k) from c)", false},
		{"should take one of a table whose key does not cascade", "update p set k = (select max(k) from u where u.p = x)", false},
		{"should take one where the update sets no column that a key references", "update p set x = (select max(k) from c where c.p = x)", false},
		{"should take a subquery of WHERE", "update p set k = 1 where exists (select 1 from c where c.p = x)", false},
		{"should take a delete", "delete from p where exists (select 1 from c where c.p = x)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			got := stmttest.CascadeRefusals(s, cascading{})
			is.Equal(t, test.refused, len(got) == 1, strings.Join(got, "\n"))
			if test.refused {
				is.True(t, strings.HasSuffix(got[0], " (at offset 17)"), got[0])
			}
		})
	}
}
