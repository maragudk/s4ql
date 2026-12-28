package stmttest_test

import (
	"fmt"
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
	for _, test := range []struct{ name, src, table string }{
		{"should refuse an insert of a select of a table that a cascade of its DO UPDATE changes", "insert into p (x, k) select 1, max(k) from C where true on conflict (x) do update set k = excluded.k", "C"},
		{"should refuse one of a body with a table that a cascade of a cascade changes", "insert into p (x, k) select 1, max(k) from (select k from d) where true on conflict (x) do update set k = excluded.k", "d"},
		{"should take one of the table of the insert", "insert into p (x, k) select 1, max(k) from p where true on conflict (x) do update set k = excluded.k", ""},
		{"should take one of a table whose key does not cascade", "insert into p (x, k) select 1, max(k) from u where true on conflict (x) do update set k = excluded.k", ""},
		{"should take one whose DO UPDATE sets no column that a key references", "insert into p (k, x) select 1, max(k) from c where true on conflict (k) do update set x = excluded.x", ""},
		{"should take one without DO UPDATE", "insert into p (x, k) select 1, max(k) from c where true on conflict do nothing", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			var want []string
			if test.table != "" {
				want = []string{fmt.Sprintf("s4ql: not supported: INSERT of a SELECT that reads a table whose rows ON UPDATE CASCADE of its DO UPDATE changes (at offset %v)", strings.Index(test.src, "from "+test.table)+len("from "))}
			}
			is.EqualSlice(t, want, stmttest.CascadeRefusals(s, cascading{}))
		})
	}
}
