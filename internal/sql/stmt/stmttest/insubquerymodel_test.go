package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// setTable gives the table a or b of [joinQuery], and each of them for a subquery of IN.
func setTable(n stmt.Name) stmttest.JoinTable {
	if n.Raw == "" {
		return stmttest.JoinTable{}
	}
	return stmttest.JoinTable{
		Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
		Indexes: []stmttest.TableIndex{{Name: n.Value + "_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
		Others:  setTable,
	}
}

func planSets(t *testing.T, src string, args ...any) *stmttest.JoinModel {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err)
	sel := s.(*stmt.Select)
	tables := []stmttest.JoinTable{setTable(sel.Table)}
	for _, j := range sel.Joins {
		tables = append(tables, setTable(j.Table))
	}
	m, err := stmttest.PlanJoin(sel, args, tables, nil, joinQuery(t))
	is.NotError(t, err)
	return m
}

func TestJoinModel_Outcome_sets(t *testing.T) {
	// The rows of a are (1, 1, 1), (2, 7, 0), (3, null, 2), and (4, 1, 3), and those of b (1, 1, 0),
	// (2, 1, 5), (3, null, 6), and (4, 3, 7).
	for _, test := range []struct{ name, src, rows, err string }{
		{name: "should keep the rows whose value is one of the subquery", src: "select k from a where g in (select g from b)", rows: "1 4"},
		{name: "should keep no row of NOT IN beside a NULL", src: "select k from a where g not in (select g from b)"},
		{name: "should leave out a NULL of NOT IN", src: "select k from a where g not in (select k from b where k > 1)", rows: "1 2 4"},
		{name: "should keep a NULL of NOT IN beside no value", src: "select k from a where g not in (select g from b where k > 9)", rows: "1 2 3 4"},
		{name: "should compute the left side also beside no value", src: "select k from a where 6 / h not in (select g from b where k > 9)", rows: "1", err: stmttest.JoinDivision},
		{name: "should compute a subquery with groups, and one with DISTINCT", src: "select k from a where k in (select count(*) from b group by g) and h in (select distinct h - 4 from b)", rows: "1"},
		{name: "should compute a subquery that is a join", src: "select k from a where k in (select x.k from a x left join b y on y.k = x.g where y.k is null)", rows: "2 3"},
		{name: "should compute a subquery that is a join of three tables", src: "select k from a where k in (select x.k from a x join b y on y.k = x.k left join b z on z.k = y.g where z.k is null)", rows: "3"},
		{name: "should take the order and the LIMIT of the subquery", src: "select k from a where k in (select k from b order by h desc, k limit 2)", rows: "3 4"},
		{name: "should give the error of a subquery before any row", src: "select k from a where k in (select 6 / h from b)", err: stmttest.JoinDivision},
		{name: "should not give the error of a subquery that no row reaches", src: "select k from a where k < 9 or k in (select 6 / h from b)", rows: "1 2 3 4"},
		{name: "should give the error of a subquery with the first row that reaches it", src: "select k from a where k < 3 or k in (select 6 / h from b)", rows: "1 2", err: stmttest.JoinDivision},
		{name: "should filter groups", src: "select g, count(*) from a group by g having count(*) in (select k from b where k > 1)", rows: "1,2"},
		{name: "should match the pairs of a left join", src: "select a.k, b.k from a left join b on b.k = a.k and b.k in (select g from a)", rows: "1,1 2,null 3,null 4,null"},
		{name: "should give the error of a subquery of several columns", src: "select k from a where k in (select k, g from b)", err: "1/1: sub-select returns 2 columns - expected 1"},
		{name: "should compute the groups that a condition of HAVING leaves out", src: "select g, sum(k - k + 9223372036854775807) from a group by g having g in (select k from b where k = 9)", err: "sqlite: integer overflow (code 1)"},
		{name: "should drop an order by a result column without a LIMIT", src: "select k from a where k in (select distinct h - 4 as x from b order by x)", rows: "1 2 3"},
		{name: "should count the columns of a star over a join", src: "select k from a where k in (select * from b x join a y on y.k = x.k)", err: "1/1: sub-select returns 6 columns - expected 1"},
		{name: "should count the columns of a star of one table beside another column", src: "select k from a where k in (select y.*, x.k from b x join a y on y.k = x.k)", err: "1/1: sub-select returns 4 columns - expected 1"},
		{name: "should count the columns of a star", src: "select k from a where k in (select * from b)", err: "1/1: sub-select returns 3 columns - expected 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := planSets(t, test.src)
			is.Equal(t, "", m.Refusal())
			got, err := m.Outcome(nil)
			is.NotError(t, err)
			is.Equal(t, test.rows, strings.Join(got.Rows, " "))
			is.Equal(t, test.err, kindOfError(got.Err))
		})
	}
}

// unordered is the refusal of a subquery of the table b with a LIMIT and no ORDER BY.
const unordered = "LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of b, such as its primary key k (at offset "

func TestJoinModel_Refusal_sets(t *testing.T) {
	for _, test := range []struct{ name, src, want string }{
		{"should not refuse a correlated subquery", "select k from a where k in (select k from b where b.h = a.h)", ""},
		{"should refuse a LIMIT of the subquery without an order", "select k from a where k in (select k from b limit 1)", unordered},
		{"should refuse an order outside the list of a DISTINCT without a LIMIT", "select k from a where k in (select distinct g from b order by k)", "ORDER BY k outside the list of SELECT DISTINCT; "},
		{"should take an order in the list of a DISTINCT without a LIMIT", "select k from a where k in (select distinct g from b order by g)", ""},
		{"should refuse a join of the subquery without a lookup", "select k from a where k in (select x.k from a x join b y on y.h = x.k)", "join without a lookup on b; create an index on b(h)"},
		{"should give the refusal of a subquery before that of the select", "select k from a where k in (select k from b limit 1) order by g limit 1", unordered},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, planSets(t, test.src).Refusal())
		})
	}
}

func TestJoinModel_Judge_setRefusals(t *testing.T) {
	const src = "select k from a where k in (select k from b limit 1) and k in (select x.k from a x join b y on y.h = x.k)"
	for _, refused := range []string{unordered + "44)", "join without a lookup on b; create an index on b(h) (at offset 90)"} {
		t.Run("should take the refusal of either subquery: "+refused, func(t *testing.T) {
			got, err := planSets(t, src).Judge(stmttest.JoinOutcome{Refused: refused}, nil)
			is.NotError(t, err)
			is.Equal(t, "", got)
		})
	}
	t.Run("should take the refusal of the second subquery with a name in quotes", func(t *testing.T) {
		got, err := planSets(t, `select k from a where k in (select k from b limit 1) and k in (select distinct g from b as "q x" order by "q x".k limit 1)`).Judge(stmttest.JoinOutcome{Refused: `ORDER BY "q x".k outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 90)`}, nil)
		is.NotError(t, err)
		is.Equal(t, "", got)
	})
	t.Run("should take no other refusal", func(t *testing.T) {
		got, err := planSets(t, src).Judge(stmttest.JoinOutcome{Refused: "join without a lookup on a; create an index on a(h) (at offset 90)"}, nil)
		is.NotError(t, err)
		is.True(t, got != "")
	})
}

func TestDistinctModel_Judge_setRefusals(t *testing.T) {
	t.Run("should take the refusal of the second subquery with a name in quotes", func(t *testing.T) {
		s, err := stmt.Check(`select distinct k from a where k in (select k from b limit 1) and k in (select distinct g from b as "q x" order by "q x".k limit 1)`)
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		m, err := stmttest.PlanDistinct(sel, nil, []stmttest.JoinTable{setTable(sel.Table)}, nil, joinQuery(t))
		is.NotError(t, err)
		got, err := m.Judge(stmttest.JoinOutcome{Refused: `ORDER BY "q x".k outside the list of SELECT DISTINCT; read the values in a statement of its own, and write them in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments (at offset 90)`}, nil)
		is.NotError(t, err)
		is.Equal(t, "", got)
	})
}

func TestJoinModel_Judge_sets(t *testing.T) {
	const src = "select k from a where g in (select g from b)"
	event := func(more ...string) map[string]string {
		e := map[string]string{"statement.access": "full_scan", "statement.direction": "forward", "statement.spool_rows": "2", "statement.in.values": "2", "statement.in.null": "true"}
		for i := 0; i < len(more); i += 2 {
			e[more[i]] = more[i+1]
		}
		return e
	}
	for _, test := range []struct {
		name string
		rows []string
		e    map[string]string
		want string
	}{
		{"should take the rows and the event of SQLite", []string{"1", "4"}, event(), ""},
		{"should report a row twice", []string{"1", "1", "4"}, event(), "with rows too many"},
		{"should report values outside the budget", []string{"1", "4"}, event("statement.spool_rows", "0"), `statement.spool_rows "0", and the model "2"`},
		{"should report values that were counted twice", []string{"1", "4"}, event("statement.in.values", "3"), `statement.in.values "3", and the model "2"`},
		{"should report a NULL that was lost", []string{"1", "4"}, event("statement.in.null", "false"), `statement.in.null "false", and the model "true"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			kinds := map[string]int{}
			failure, err := planSets(t, src).Judge(stmttest.JoinOutcome{Rows: test.rows, Event: test.e}, func(kind string) { kinds[kind]++ })
			is.NotError(t, err)
			if test.want != "" {
				is.True(t, strings.Contains(failure, test.want), failure)
				return
			}
			is.Equal(t, "", failure)
			for _, kind := range []string{"IN in WHERE", "subquery with a NULL", "subquery with a value twice", "row that IN beside a NULL lets through", "row that IN beside a NULL leaves out"} {
				is.Equal(t, 1, kinds[kind], fmt.Sprint(kind, " in ", kinds))
			}
		})
	}
}

func TestJoinModel_Judge_setsOfChains(t *testing.T) {
	t.Run("should count where a join of three tables has its subqueries, and that one is such a join", func(t *testing.T) {
		m := planSets(t, "select a.k from a join b on b.k = a.k and b.k in (select k from a) left join b c on c.k = b.k and (c.k = 9 or c.k not in (select k from b)) where a.k in (select x.k from a x left join b y on y.k = x.k left join b z on z.k = y.k)")
		want, err := m.Outcome(nil)
		is.NotError(t, err)
		kinds := map[string]int{}
		// Without an event the counts are those of an engine that writes none.
		_, err = m.Judge(stmttest.JoinOutcome{Rows: want.Rows, Err: want.Err}, func(kind string) { kinds[kind]++ })
		is.NotError(t, err)
		for _, kind := range []string{"in in ON of an inner join of a join of three tables", "in in ON of a left join of a join of three tables", "in in WHERE of a join of three tables", "a subquery of a join of three tables"} {
			is.Equal(t, 1, kinds[kind], fmt.Sprint(kind, " in ", kinds))
		}
	})

	t.Run("should count the columns of a star by the names that SQLite takes as one", func(t *testing.T) {
		m := planSets(t, `select k from a where k in (select "K".* from b as "K" join b as "\u212a" on "\u212a".k = "K".k)`)
		got, err := m.Outcome(nil)
		is.NotError(t, err)
		is.Equal(t, "1/1: sub-select returns 3 columns - expected 1", got.Err)
	})
}

func TestHasSetInOr(t *testing.T) {
	for src, want := range map[string]bool{
		"select k from a where k in (select k from b) or k = 1":                                true,
		"select a.k from a join b on b.k = a.k and (a.k = 1 or a.k not in (select k from b))":  true,
		"select g from a group by g having g = 1 or g in (select k from b)":                    true,
		"select k from a where k in (select k from b where k = 1 or k = 2)":                    false,
		"select k from a where k in (select k from b) and (k = 1 or k = 2)":                    false,
		"select g from a group by g having g in (select k from b) and (g = 1 or count(*) = 1)": false,
	} {
		t.Run(fmt.Sprint("should give ", want, " for ", src), func(t *testing.T) {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, want, stmttest.HasSetInOr(s.(*stmt.Select)))
		})
	}
}

func TestPlanOrWrite_sets(t *testing.T) {
	plan := func(t *testing.T, src string) *stmttest.OrWrite {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		w, err := stmttest.PlanOrWrite(src, s, nil, setTable(stmttest.OrTable(s)), nil, joinQuery(t))
		is.NotError(t, err)
		return w
	}

	t.Run("should change the rows of the state before the write", func(t *testing.T) {
		w := plan(t, "update a set g = 3 where g in (select max(g) from a) returning k")
		is.Equal(t, `update a set g = 3 where "k" in (2) returning k`, w.Keyed)
	})

	t.Run("should take the refusal of the subquery alone, with the prefix of the driver or without it", func(t *testing.T) {
		w := plan(t, "delete from a where k in (select k from b limit 1)")
		is.True(t, w.Judge("", "LIMIT without ORDER BY; add an ORDER BY", nil) != "")
		is.Equal(t, "", w.Judge("", unordered+"45)", nil))
		is.Equal(t, "", w.Judge("", "s4ql: not supported: "+unordered+"45)", nil))
		is.True(t, w.Judge("", "", nil) != "")
		is.True(t, w.Judge("", "correlated subquery in IN", nil) != "")
		is.True(t, plan(t, "delete from a where k in (select k from b)").Judge("", "LIMIT without ORDER BY; ", nil) != "")
	})
}

func TestFormOf(t *testing.T) {
	for _, test := range []struct{ src, want string }{
		{"select k from a where k in (select k from b) or k = 1", "in: "},
		{"update a set g = 1 where k in (select k from b)", "in: "},
		{"delete from a where k not in (select k from b)", "in: "},
		{"select count(*) from a having count(*) in (select k from b)", "in: "},
		{"select k from a where k = 1 or g = 1", "or: "},
		{"select k from a where k in (1, 2) and g = (select max(g) from b)", ""},
		{"insert into a values (1, 1, 1)", ""},
		{"select k from a where k in (select k from b) and g like '1'", "in: "},
		{"select k from a where g like '1' or k = 1", "like: "},
	} {
		s, err := stmt.Check(test.src)
		is.NotError(t, err)
		is.Equal(t, test.want, stmttest.FormOf(s), test.src)
	}
}
