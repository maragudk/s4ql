package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_uniqueOrders(t *testing.T) {
	t.Run("should write statements that the statement pass takes, of every form, with each refusal and the statement that follows it", func(t *testing.T) {
		forms, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.UniqueOrder.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				if c.Statements > 0 {
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				is.True(t, c.Supported, c.Src)
				if c.Refusal != "" {
					refused[c.Refusal]++
				}
				if c.Follows != "" {
					followed[c.Follows]++
				}
				sel, ok := s.(*stmt.Select)
				switch {
				case strings.Contains(c.Src, "(select k from people"):
					forms["a subquery"]++
				case !ok:
					forms["a write"]++
				case stmttest.Compounds(sel):
					forms["a compound"]++
				case stmttest.HasWindow(sel):
					forms["a window function"]++
				case sel.Body != nil && sel.Distinct:
					forms["a DISTINCT of a body"]++
				case sel.Body != nil && sel.Body.Select.Distinct:
					forms["a body with DISTINCT"]++
				case sel.Body != nil:
					forms["a body"]++
				case sel.Distinct:
					forms["a DISTINCT"]++
				case sel.Joins != nil:
					forms["a join"]++
				default:
					forms["a select"]++
				}
			}
		}
		for _, form := range []string{"a subquery", "a write", "a compound", "a window function", "a body", "a body with DISTINCT", "a DISTINCT of a body", "a DISTINCT", "a join", "a select"} {
			is.True(t, forms[form] >= 100, form)
		}
		is.Equal(t, 22, len(refused))
		is.Equal(t, len(refused), len(followed))
	})
}

// TestModels_uniqueOrders asks each model whether an order is total on two tables with unique indexes, of h, which
// takes no NULL, of g, which does, of i and j together, which take none, and on one that is not unique, of f.
func TestModels_uniqueOrders(t *testing.T) {
	table := func(n stmt.Name) stmttest.JoinTable {
		of := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"},
			{Name: "i", Type: "INT"}, {Name: "j", Type: "INT"}, {Name: "f", Type: "INT"}}}
		for _, index := range []struct {
			name    string
			columns []int
			unique  bool
		}{{"_g", []int{1}, true}, {"_h", []int{2}, true}, {"_ij", []int{3, 4}, true}, {"_f", []int{5}, false}} {
			ix := stmttest.TableIndex{Name: n.Value + index.name, Unique: index.unique}
			for _, position := range index.columns {
				ix.Columns = append(ix.Columns, stmttest.IndexKeyColumn{Position: position})
			}
			of.Indexes = append(of.Indexes, ix)
		}
		return of
	}
	query := joinQuery(t, "drop table a", "drop table b", "create table a (k int primary key, g int unique, h int not null unique, i int not null, j int not null, f int not null, unique (i, j)) strict, without rowid",
		"create table b (k int primary key, g int unique, h int not null unique, i int not null, j int not null, f int not null, unique (i, j)) strict, without rowid")
	refusal := func(t *testing.T, src string) string {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err, src)
		q := s.(*stmt.Select)
		if q.Body != nil {
			m, err := stmttest.PlanBody(q, nil, table, nil, query)
			is.NotError(t, err, src)
			return m.Refusal()
		}
		tables := []stmttest.JoinTable{table(q.Table)}
		for _, j := range q.Joins {
			tables = append(tables, table(j.Table))
		}
		var m interface{ Refusal() string }
		switch {
		case q.Distinct:
			m, err = stmttest.PlanDistinct(q, nil, tables, nil, query)
		case stmttest.HasWindow(q):
			m, err = stmttest.PlanWindow(q, nil, tables, nil, query)
		default:
			m, err = stmttest.PlanJoin(stmttest.Named(q, stmttest.ColumnsOf(tables)...), nil, tables, nil, query)
		}
		is.NotError(t, err, src)
		return m.Refusal()
	}
	// Each %v is an order of the table a.
	for _, test := range []struct{ name, src string }{
		{"a select", "select k, f from a order by %v limit 1"},
		{"a join", "select a.k, a.f from a join b on b.k = a.f order by b.h, %v limit 1"},
		{"a left join", "select a.f, a.k from b left join a on a.f = b.k order by b.i, %v, b.j limit 1"},
		{"a DISTINCT", "select distinct * from a order by %v limit 1"},
		{"a window", "select f, row_number() over (order by %v) from a"},
		{"a window with a partition", "select f, row_number() over (partition by f order by %v) from a"},
		{"a merged body", "select k, f from (select * from a) as a order by %v limit 1"},
		{"a streamed body", "select k, f from (select * from a order by k limit 3) as a order by %v limit 1"},
		{"a window over a body", "select row_number() over (order by %v) from (select * from a) as a"},
	} {
		t.Run("should take a unique set without NULL for the order of "+test.name+", and no other", func(t *testing.T) {
			for by, total := range map[string]bool{
				"a.h": true, "a.h desc": true, "a.j, a.f, a.i": true, "a.k": true, "a.g, a.h": true,
				"a.g": false, "a.i": false, "a.j, a.g": false, "a.f": false, "a.f, a.i": false,
			} {
				src := fmt.Sprintf(test.src, by)
				got := refusal(t, src)
				is.Equal(t, total, got == "", src+": "+got)
			}
		})
	}

	t.Run("should not take a set of which a body shows one column", func(t *testing.T) {
		is.True(t, refusal(t, "select i, k from (select i, k from a) as a order by i limit 1") != "")
		is.Equal(t, "", refusal(t, "select i from (select i, j from a) as a order by i, j limit 1"))
	})

	t.Run("should say what an order lacks, for each table of a join and of a body", func(t *testing.T) {
		for src, want := range map[string]string{
			"select a.f from a join b on b.k = a.k order by a.g, b.i limit 1":                                                     "LIMIT on a join without ORDER BY on all primary keys",
			"select a.f, b.f from a join b on b.k = a.k order by a.h limit 1":                                                     "",
			"select a.f, b.h from a join b on b.f = a.f order by a.h limit 1":                                                     "LIMIT on a join without ORDER BY on all primary keys",
			"select f from (select * from a) as a order by i, g limit 1":                                                          "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY",
			"select 1 from (select i, j, g, h from a) as a order by i limit 1":                                                    "",
			"select row_number() over (order by n) from (select a.k, a.h, b.k as m, b.g as n from a join b on b.k = a.k) as a":    "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window",
			"select h from (select distinct h, f from a) as a order by f limit 1":                                                 "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY",
			"select distinct h, f from (select h, f, k from a) as a order by f limit 1":                                           "LIMIT on SELECT DISTINCT under an ORDER BY that can tie",
			"select distinct f, f + 1 as g from (select distinct f from a) as a limit 1":                                          "LIMIT on SELECT DISTINCT without ORDER BY",
			"select distinct h, f + 1 as g from (select h, f from a) as a order by h limit 1":                                     "",
			"select distinct *, 1 as o from (select h, f from a) as a order by f limit 1":                                         "LIMIT on SELECT DISTINCT under an ORDER BY that can tie",
			"select distinct f, lower(f) as g from (select f from a) as a order by f limit 1":                                     "",
			"select f from (select distinct f, g, g + 1 as n from (select distinct f, g from a) as a) as a order by g, f limit 1": "",
			"select distinct f + 1 as g, f + 1 as h from (select f from a) as a order by g limit 1":                               "",
			"select distinct f, j from (select h, f, j from a) as a order by j, f limit 1":                                        "",
			"select distinct f, f + 1 as g from (select distinct f from a) as a order by f limit 1":                               "",
		} {
			is.Equal(t, want, refusal(t, src), src)
		}
	})

	t.Run("should count the terms of PARTITION BY", func(t *testing.T) {
		is.Equal(t, "", refusal(t, "select f, row_number() over (partition by j order by i) from a"))
		is.True(t, refusal(t, "select f, row_number() over (partition by f order by i) from a") != "")
	})

	t.Run("should name the indexes that a subquery needs", func(t *testing.T) {
		for src, want := range map[string]string{
			"select k from a where k in (select k from b order by h limit 2) and h = (select k from a order by j, i limit 1)": "a_ij,b_h",
			"select k from a where k in (select k from b order by k, h limit 2)":                                              "",
			"select k from (select k from a where k in (select k from b order by h limit 2)) as x":                            "b_h",
			"select k from a where k in (select distinct f from b where h = 2 limit 2)":                                       "b_h",
			"select k from a where k in (select distinct h from b where h = 2 limit 2)":                                       "",
			"select k from a where k in (select distinct h from b order by h limit 2)":                                        "",
			"select k from a where k in (select distinct a.f from b where h = 2 limit 2)":                                     "",
			"select k from a where k = 1 or exists (select distinct f from b where h = 2 limit 2)":                            "",
			"select a.k from a join b on b.k = a.k and exists (select f from b where h = 2 limit 2)":                          "",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			is.Equal(t, want, stmttest.SubqueryNeeds(s.(*stmt.Select), table), src)
		}
	})
}
