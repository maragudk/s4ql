package stmttest_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// joinQuery runs a query on the tables a and b, each with a key, a column that can be NULL, one that
// cannot, and an index of g, after the statements more.
func joinQuery(t *testing.T, more ...string) stmttest.JoinQuery {
	t.Helper()
	const columns = " (k int primary key, g int, h int not null) strict, without rowid"
	return walkQuery(t, append([]string{"create table a" + columns, "create table b" + columns, "create index a_g on a (g)", "create index b_g on b (g)",
		"insert into a values (1, 1, 1), (2, 7, 0), (3, null, 2), (4, 1, 3)", "insert into b values (1, 1, 0), (2, 1, 5), (3, null, 6), (4, 3, 7)"}, more...)...)
}

// planJoin of the text src on the tables of [joinQuery].
func planJoin(t *testing.T, src string, forced *stmttest.Access, query stmttest.JoinQuery, args ...any) *stmttest.JoinModel {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err)
	table := func(index string) stmttest.JoinTable {
		return stmttest.JoinTable{
			Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
			Indexes: []stmttest.TableIndex{{Name: index, Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
		}
	}
	sel := s.(*stmt.Select)
	tables := []stmttest.JoinTable{table(sel.Table.Value + "_g")}
	for _, j := range sel.Joins {
		tables = append(tables, table(j.Table.Value+"_g"))
	}
	m, err := stmttest.PlanJoin(stmttest.Named(sel, stmttest.ColumnsOf(tables)...), args, tables, forced, query)
	is.NotError(t, err)
	return m
}

// kindOfError leaves out the operator and the place of an error.
func kindOfError(err string) string {
	kind, _, _ := strings.Cut(err, " in ")
	return kind
}

func TestJoinModel_Outcome_having(t *testing.T) {
	const src = "select count(*) from a join b on b.k = a.k where b.k > ? group by 6 / a.h having 6 / a.h is not null"
	for _, test := range []struct {
		name  string
		above int64
		want  string
	}{
		{"should fail first in HAVING on a term of the groups", 1, fmt.Sprintf("%v in / (at offset %v)", stmttest.JoinDivision, strings.LastIndex(src, "6 / "))},
		{"should test HAVING on a term of the groups after the conditions of the join", 2, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := planJoin(t, src, nil, joinQuery(t), test.above).Outcome(make([]bool, 2))
			is.NotError(t, err)
			is.Equal(t, test.want, got.Err)
		})
	}
}

func TestJoinModel_Outcome(t *testing.T) {
	const drawn, sorted = "1,1 1,2 2,null 3,null 4,1 4,2", " order by b.h desc, a.k, b.k"
	tests := []struct {
		name, src string
		backward  []bool
		rows, err string
	}{
		{name: "should give the pairs of a left join and a row of NULLs for each row without one", src: "select a.k, b.k from a left join b on b.g = a.g", rows: drawn},
		{name: "should turn the outer loop alone", src: "select a.k, b.k from a left join b on b.g = a.g", backward: []bool{true, false}, rows: "4,1 4,2 3,null 2,null 1,1 1,2"},
		{name: "should turn the inner loop alone", src: "select a.k, b.k from a left join b on b.g = a.g", backward: []bool{false, true}, rows: "1,2 1,1 2,null 3,null 4,2 4,1"},
		{name: "should give the one row of an aggregate with HAVING over no pair", src: "select count(*) from a join b on b.k = a.k where b.k > 99 having count(*) = 0", rows: "0"},
		{name: "should give the pairs alone of an inner join", src: "select a.k, b.k from a join b on b.g = a.g", rows: "1,1 1,2 4,1 4,2"},
		{name: "should keep the order of the loops where the terms of ORDER BY tie", src: "select a.k, b.k from a join b on b.g = a.g order by a.g", backward: []bool{true, true}, rows: "4,2 4,1 1,2 1,1"},
		{name: "should not turn a delivered order", src: "select a.k, b.k from a join b on b.k = a.k order by a.k", backward: []bool{true, true}, rows: "1,1 2,2 3,3 4,4"},
		{name: "should test ON for each row of an outer table beside an empty lookup", src: "select a.k, b.k from a join b on 6 / a.h > 0 and b.k = 99", err: stmttest.JoinDivision},
		{name: "should give the pairs before an error of ON", src: "select a.k, b.k from a left join b on b.g = a.g and 6 / b.h > 0", backward: []bool{false, true}, rows: "1,2", err: stmttest.JoinDivision},
		{name: "should guard WHERE of a left join by ON", src: "select a.k, b.k from a left join b on b.g = a.g and b.h > 0 where 6 / b.h > 0", rows: "1,2 4,2"},
		{name: "should not guard WHERE of an inner join by ON", src: "select a.k, b.k from a join b on b.g = a.g and b.h > 0 where 6 / b.h > 0", err: stmttest.JoinDivision},
		{name: "should give rows of NULLs under a false constant of ON", src: "select a.k, b.k from a left join b on b.g = a.g and 1 = 0", rows: "1,null 2,null 3,null 4,null"},
		{name: "should give no row under a false constant of WHERE", src: "select a.k, b.k from a left join b on b.g = a.g where 1 = 0"},
		{name: "should keep the order of the loops under the alias of a value", src: "select a.k, 7 as n from a join b on b.g = a.g order by n", backward: []bool{true, false}, rows: "4,7 4,7 1,7 1,7"},
		{name: "should order the rows of one table that tie on the alias of an expression by the primary key, also beside a scan by an index", src: "select k, g * 0 as n from a where g > 0 order by n", backward: []bool{true, false}, rows: "4,0 2,0 1,0"},
		{name: "should compute the select list of every pair before a sort gives a row", src: "select a.k, 6 / b.h from a join b on b.g = a.g" + sorted, err: stmttest.JoinDivision},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := planJoin(t, test.src, nil, joinQuery(t)).Outcome(test.backward)
			is.NotError(t, err)
			is.Equal(t, test.rows, strings.Join(got.Rows, " "))
			is.Equal(t, test.err, kindOfError(got.Err))
		})
	}

	t.Run("should test every pair before a sort gives a row, also where the loops give the order of a first column of TEXT", func(t *testing.T) {
		s, err := stmt.Check("select x.k from t x join t y on y.k = x.k where 6 / x.h > 0 order by x.k desc, y.h, y.k limit 1")
		is.NotError(t, err)
		table := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "TEXT", PrimaryKey: true}, {Name: "h", Type: "INT"}}}
		query := joinQuery(t, "create table t (k text primary key, h int not null) strict, without rowid", "insert into t values ('a', 0), ('b', 1), ('c', 1)")
		m, err := stmttest.PlanJoin(s.(*stmt.Select), nil, []stmttest.JoinTable{table, table}, nil, query)
		is.NotError(t, err)
		for _, backward := range [][]bool{{true, false}, {false, true}} {
			got, err := m.Outcome(backward)
			is.NotError(t, err)
			is.Equal(t, stmttest.JoinDivision, kindOfError(got.Err))
		}
	})

	t.Run("should name the operator that fails and its place", func(t *testing.T) {
		src := "select a.k from a left join b on b.g = a.g and b.h + 9223372036854775807 > 0 where b.h * 9223372036854775807 > 0"
		got, err := planJoin(t, src, nil, joinQuery(t)).Outcome([]bool{false, true})
		is.NotError(t, err)
		is.Equal(t, fmt.Sprintf("s4ql: integer overflow in + (at offset %v)", strings.Index(src, "b.h + ")), got.Err)
	})

	t.Run("should give the error of a subquery of two rows", func(t *testing.T) {
		src := "select a.k from a join b on b.k = a.k where a.k = (select k from b)"
		got, err := planJoin(t, src, nil, joinQuery(t)).Outcome([]bool{})
		is.NotError(t, err)
		is.Equal(t, fmt.Sprintf("%v (at offset %v)", stmttest.JoinTwoRows, strings.Index(src, "(select")), got.Err)
	})

	t.Run("should not compute a constant of HAVING for LIMIT 0", func(t *testing.T) {
		got, err := planJoin(t, "select a.k, count(*) from a join b on b.k = a.k group by a.k having 1 / ? = 1 order by a.k limit 0", nil, joinQuery(t), int64(0)).Outcome([]bool{})
		is.NotError(t, err)
		is.Equal(t, "", got.Err)
	})
}

func TestInOrder(t *testing.T) {
	t.Run("should find both primary keys at the positions of a *", func(t *testing.T) {
		table := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT"}}}
		for src, want := range map[string]bool{
			"select * from a join b on b.k = a.k order by 1, 3": true,
			"select * from a join b on b.g = a.g order by 1, 3": true,
			"select * from a join b on b.g = a.g order by 1, 2": false,
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, want, inOrder(s.(*stmt.Select), table), src)
		}
	})
}

// inOrder is what [stmttest.InOrder] says of s, whose tables are all like table.
func inOrder(s *stmt.Select, table stmttest.JoinTable) bool {
	_, ok := stmttest.InOrder(s, func(stmt.Name) stmttest.JoinTable { return table }, nil)
	return ok
}

func TestJoinModel_Refusal(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"should ask an inner join for a lookup", "select a.k from a join b on b.h = a.k", "join without a lookup on b"},
		{"should take a lookup of WHERE for an inner join", "select a.k from a join b on b.h = a.k where b.k = a.g", ""},
		{"should not take a lookup of WHERE for a left join", "select a.k from a left join b on b.h = a.k where b.k = a.g", "left join without a lookup on b"},
		{"should ask a left join for the column of its ON where WHERE has none that leads a key", "select a.k from a left join b on b.h = a.k where b.h = a.g", "left join without a lookup on b"},
		{"should ask a LIMIT for both keys", "select a.k, b.k from a join b on b.g = a.g order by a.k limit 1", "LIMIT on a join without ORDER BY on all primary keys"},
		{"should ask a LIMIT for no key of a table that does not show", "select a.g from a join b on b.k = a.k order by a.k limit 1", ""},
		{"should take a key that a condition of WHERE or of ON pins", "select a.g, b.g from a join b on b.k = a.k and b.k = 2 where a.k = 1 limit 1", ""},
		{"should not take one that the ON of a left join tests", "select a.g, b.g from a left join b on b.k = a.g and a.k = 2 limit 1", "LIMIT on a join without ORDER BY on all primary keys"},
		{"should refuse a term of ORDER BY that repeats a grouping term named by its alias", "select a.g + 1 as n, count(*) from a join b on b.k = a.k group by n order by n, a.g + 1", "column named twice in ORDER BY (at offset 80)"},
		{"should name the LIMIT before the lookup", "select a.k from a join b on b.h = a.k limit 1", "LIMIT on a join without ORDER BY on all primary keys"},
		{"should ask a LIMIT on groups for the terms of GROUP BY", "select a.k from a join b on b.k = a.k group by a.k limit 1", "LIMIT without ORDER BY on every GROUP BY column"},
		{"should take a LIMIT with both keys", "select a.k from a join b on b.k = a.k order by b.k, a.k limit 1", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, planJoin(t, test.src, nil, joinQuery(t)).Refusal())
		})
	}
}

func TestPlanJoin(t *testing.T) {
	tests := []struct {
		name, src string
		forced    *stmttest.Access
		access    stmttest.Access
		err       string
	}{
		{name: "should read an outer table by the rules", src: "select a.k from a join b on b.k = a.k where a.g > 1", access: stmttest.Access{Index: "a_g", Lower: int64(1), LowerOpen: true}},
		{name: "should read the outer table of a left join without the conditions of ON", src: "select a.k from a left join b on b.k = a.k and a.g > 1", access: stmttest.Access{Full: true}},
		{name: "should read nothing for a NULL", src: "select a.k from a join b on b.k = a.k where a.k = (select k from b where k = 99)", access: stmttest.Access{None: true}},
		{name: "should read nothing for a NULL by a forced index", src: "select a.k from a join b on b.k = a.k where a.k = (select k from b where k = 99)", forced: &stmttest.Access{Index: "a_g"}, access: stmttest.Access{None: true}},
		{name: "should read every row for a NULL by a forced scan", src: "select a.k from a join b on b.k = a.k where a.k = (select k from b where k = 99)", forced: &stmttest.Access{Full: true}, access: stmttest.Access{Full: true}},
		{name: "should read the range of a forced index alone", src: "select a.k from a join b on b.k = a.k where 6 / a.h > 0 and a.g < 3", forced: &stmttest.Access{Index: "a_g"}, access: stmttest.Access{Index: "a_g"}},
		{name: "should fail for a row that a forced scan reads", src: "select a.k from a join b on b.k = a.k where 6 / a.h > 0 and a.g < 3", forced: &stmttest.Access{Full: true}, access: stmttest.Access{Full: true}, err: stmttest.JoinDivision},
		{name: "should read nothing beside an EXISTS that finds nothing", src: "select a.k from a join b on b.k = a.k where 6 / a.h > 0 and exists (select * from b where k = 99)", access: stmttest.Access{None: true}},
		{name: "should read nothing beside an EXISTS that finds nothing by a forced index", src: "select a.k from a join b on b.k = a.k where 6 / a.h > 0 and exists (select * from b where k = 99)", forced: &stmttest.Access{Index: "a_g"}, access: stmttest.Access{None: true}},
		{name: "should test the conditions before an EXISTS that finds nothing by a forced scan", src: "select a.k from a join b on b.k = a.k where 6 / a.h > 0 and exists (select * from b where k = 99)", forced: &stmttest.Access{Full: true}, access: stmttest.Access{Full: true}, err: stmttest.JoinDivision},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := planJoin(t, test.src, test.forced, joinQuery(t))
			got := m.Outer
			got.Pins = nil
			is.Equal(t, stmttest.Quote(accessText(test.access)), stmttest.Quote(accessText(got)))
			outcome, err := m.Outcome([]bool{})
			is.NotError(t, err)
			is.Equal(t, test.err, kindOfError(outcome.Err))
		})
	}
}

func TestPlanJoin_holds(t *testing.T) {
	tests := []struct {
		name, src string
		holds     bool
	}{
		{"should hold a subquery of one row", "a.k = (select max(k) from b where g > 0 and h is not null)", true},
		{"should hold a subquery with a LIMIT", "a.k = (select k from b order by k limit 1)", true},
		{"should hold an EXISTS", "exists (select * from b where k in (1, 99))", true},
		{"should hold a few operators in one another", "a.k * 2 + b.h - 1 > 0", true},
		{"should not hold many operators in one another", "a.k" + strings.Repeat(" + 1", 12) + " > 0", false},
		{"should not hold a subquery of groups", "a.k = (select count(*) from b group by k)", false},
		{"should not hold a subquery with HAVING", "a.k = (select count(*) from b having count(*) > 9)", false},
		{"should not hold a subquery that can overflow", "a.k = (select sum(k) from b)", false},
		{"should not hold a subquery that computes a result", "a.k = (select max(k) + 1 from b)", false},
		{"should not hold a subquery that computes the argument of an aggregate", "a.k = (select max(6 / h) from b)", false},
		{"should not hold a subquery that computes a condition", "a.k = (select k from b where 6 / h = 1)", false},
		{"should not hold a subquery that computes a value of a condition", "a.k = (select k from b where k = h + 1)", false},
		{"should not hold a subquery that computes an element of a list", "exists (select * from b where k in (h + 1))", false},
		{"should not hold a subquery of a real", "(select r from c) is null", false},
		{"should not hold a subquery of a blob", "(select b from c) is null", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check("select a.k from a join b on b.k = a.k where " + test.src)
			is.NotError(t, err)
			table := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}}}
			query := joinQuery(t, "create table c (k int primary key, r real, b blob) strict, without rowid", "insert into c values (1, 0.5, x'01')")
			_, err = stmttest.PlanJoin(s.(*stmt.Select), nil, []stmttest.JoinTable{table, table}, nil, query)
			is.Equal(t, test.holds, err == nil, fmt.Sprint(err))
		})
	}
}

func accessText(a stmttest.Access) string {
	switch {
	case a.None:
		return "none"
	case a.Full:
		return "full"
	}
	return "index " + a.Index
}

func TestJoinModel_Judge(t *testing.T) {
	const left, inner = "select a.k, b.k from a left join b on b.g = a.g", "select a.k, b.k from a join b on b.g = a.g"
	event := func(unmatched string) map[string]string {
		kind := map[bool]string{true: "inner", false: "left"}[unmatched == ""]
		return map[string]string{"statement.access": "full_scan", "statement.join.access": "index", "statement.join.index": "b_g", "statement.join.kind": kind, "statement.join.unmatched": unmatched,
			"statement.reads": "a scan primary_key,b search b_g"}
	}
	rows := func(texts string) []string { return strings.Fields(texts) }
	tests := []struct {
		name, src string
		got       stmttest.JoinOutcome
		want      string
	}{
		{"should agree with a left join", left, stmttest.JoinOutcome{Rows: rows("1,1 1,2 2,null 3,null 4,1 4,2"), Event: event("2")}, ""},
		{"should agree with an inner join", inner, stmttest.JoinOutcome{Rows: rows("1,1 1,2 4,1 4,2"), Event: event("")}, ""},
		{"should report a join without its rows", inner, stmttest.JoinOutcome{Event: event("")}, "inner join in the order of its loops without some rows: "},
		{"should report an inner join in place of a left join", left, stmttest.JoinOutcome{Rows: rows("1,1 1,2 4,1 4,2"), Event: event("2")}, "left join in the order of its loops without some rows: "},
		{"should report a row of NULLs beside a match", left, stmttest.JoinOutcome{Rows: rows("1,1 1,2 1,null 2,null 3,null 4,1 4,2"), Event: event("2")}, "left join in the order of its loops with rows too many: "},
		{"should report another row", left, stmttest.JoinOutcome{Rows: rows("1,1 1,2 2,3 3,null 4,1 4,2"), Event: event("2")}, "left join in the order of its loops with other rows: "},
		{"should report rows in the order of another direction", inner, stmttest.JoinOutcome{Rows: rows("1,2 1,1 4,2 4,1"), Event: event("")}, "inner join in the order of its loops with its rows in another order: "},
		{"should report an error", inner, stmttest.JoinOutcome{Rows: rows("1,1 1,2"), Err: stmttest.JoinDivision}, "inner join in the order of its loops with another error: "},
		{"should report other rows before an error", inner + " and 6 / b.h > 0 order by a.k, b.k desc", stmttest.JoinOutcome{Err: stmttest.JoinDivision + " in / (at offset 47)"}, "inner join in delivered order with other rows before its error: "},
		{"should take the error of a condition before every group of a join under a LIMIT", "select a.k, count(*) from a join b on b.g = a.g and 6 / (a.k - 4) < 0 group by a.k order by a.k limit 1", stmttest.JoinOutcome{Err: stmttest.JoinDivision + " in / (at offset 52)"}, ""},
		{"should report another number of rows without a match", left, stmttest.JoinOutcome{Rows: rows("1,1 1,2 2,null 3,null 4,1 4,2"), Event: event("3")}, "the event of the join has statement.join.unmatched "},
		{"should report the error of another operator", inner + " and 6 / b.h > 0 and 5 / b.h > 0", stmttest.JoinOutcome{Err: stmttest.JoinDivision + " in / (at offset 63)"}, "inner join in the order of its loops with another error: "},
		{"should report a refusal after a row", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "join without a lookup on b (at offset 23)", Rows: rows("1")}, "the engine refuses the join after "},
		{"should report a refusal that names another table", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "join without a lookup on a (at offset 23)"}, "the engine refuses the join with "},
		{"should report a refusal that the rules do not have", inner, stmttest.JoinOutcome{Refused: "join without a lookup on b (at offset 23)"}, "the engine refuses the join with "},
		{"should report the refusal of another rule", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "LIMIT on a join without ORDER BY on all primary keys (at offset 23)"}, "the engine refuses the join with "},
		{"should take the refusal of the rules", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "join without a lookup on b (at offset 23)"}, ""},
		{"should report a refusal with something to write", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "join without a lookup on b; do this (at offset 23)"}, "the engine refuses the join with "},
		{"should report a refusal without an offset", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "join without a lookup on b"}, "the engine refuses the join with "},
		{"should report a refusal at another place", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{Refused: "join without a lookup on b (at offset 24)"}, "the engine refuses the join with "},
		{"should report rows where the rules refuse", "select a.k from a join b on b.h = a.k", stmttest.JoinOutcome{}, "the engine refuses the join with "},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			counted := false
			got, err := planJoin(t, test.src, nil, joinQuery(t)).Judge(test.got, func(string) { counted = true })
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, test.want) && (test.want == "") == (got == ""), got)
			is.Equal(t, test.want == "", counted)
		})
	}

	t.Run("should let the event count rows that tie more than once only where a value can be -0.0", func(t *testing.T) {
		for _, test := range []struct{ value, limit, held, want string }{
			{"a.k + 1", "", "4", ""}, {"a.k + 1", "", "8", "the event of the join has statement.spool_rows "}, {"a.k + 1", " limit 1", "4", "the event of the join has statement.spool_rows "},
			{"a.k * 1.0", "", "8", ""}, {"a.k * 1.0", "", "9", "the event of the join has statement.spool_rows "}, {"a.k * 1.0", "", "3", "the event of the join has statement.spool_rows "},
			{"a.k * 1.0", " limit 1", "1", ""}, {"a.k * 1.0", " limit 1", "6", ""}, {"a.k * 1.0", " limit 1", "7", "the event of the join has statement.spool_rows "}, {"a.k * 1.0", " limit 1", "2", "the event of the join has statement.spool_rows "},
		} {
			s, err := stmt.Check("select " + test.value + ", b.k from a join b on b.g = a.g order by b.k, a.k" + test.limit)
			is.NotError(t, err)
			table := func(index string) stmttest.JoinTable {
				return stmttest.JoinTable{
					Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
					Indexes: []stmttest.TableIndex{{Name: index, Columns: []stmttest.IndexKeyColumn{{Position: 1}}}}, Reals: true,
				}
			}
			m, err := stmttest.PlanJoin(s.(*stmt.Select), nil, []stmttest.JoinTable{table("a_g"), table("b_g")}, nil, joinQuery(t))
			is.NotError(t, err)
			e := event("")
			e["statement.order"], e["statement.spool_rows"] = "sorted", test.held
			of := map[bool][]string{true: rows("2,1 5,1 2,2 5,2"), false: rows("1,1 4,1 1,2 4,2")}[test.value == "a.k + 1"]
			if test.limit != "" {
				of = of[:1]
			}
			got, err := m.Judge(stmttest.JoinOutcome{Rows: of, Event: e}, func(string) {})
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, test.want) && (test.want == "") == (got == ""), fmt.Sprint(test, got))
		}
	})

	t.Run("should take the error of a condition before every group of a join, whose first term is a text in the order of its loops", func(t *testing.T) {
		const src = "select c.b, count(b.k) from c left join b on b.k = 2 where 6 / c.v > 1 group by c.b order by c.b"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		tables := []stmttest.JoinTable{
			{Columns: []stmttest.TableColumn{{Name: "a", Type: "INT", PrimaryKey: true, Place: 2}, {Name: "v", Type: "INT"}, {Name: "b", Type: "TEXT", PrimaryKey: true, Place: 1}}},
			{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}}},
		}
		query := joinQuery(t, "create table c (a int, v int not null, b text, primary key (b, a)) strict, without rowid", "insert into c values (1, 1, 'a'), (1, 2, 'b'), (1, 0, 'c')")
		m, err := stmttest.PlanJoin(stmttest.Named(s.(*stmt.Select), stmttest.ColumnsOf(tables)...), nil, tables, nil, query)
		is.NotError(t, err)
		division := stmttest.JoinDivision + fmt.Sprintf(" in / (at offset %v)", strings.Index(src, "6 /"))
		got, err := m.Judge(stmttest.JoinOutcome{Err: division}, func(string) {})
		is.NotError(t, err)
		is.Equal(t, "", got)
		got, err = m.Judge(stmttest.JoinOutcome{Rows: rows("a,1"), Err: division}, nil)
		is.NotError(t, err)
		is.True(t, strings.HasPrefix(got, "left join with aggregates with other rows before its error: "), got)
	})

	t.Run("should report rows where SQLite fails", func(t *testing.T) {
		m := planJoin(t, inner, nil, func(string, []any) ([]string, error) { return nil, errors.New("1/1: broken") })
		got, err := m.Judge(stmttest.JoinOutcome{Rows: rows("1,1 1,2 4,1 4,2")}, nil)
		is.NotError(t, err)
		is.True(t, strings.HasPrefix(got, "inner join in the order of its loops with another error: "), got)
	})

	t.Run("should report rows where a scalar subquery of the select list fails before any", func(t *testing.T) {
		m := planJoin(t, "select (select h from b) from a", nil, joinQuery(t))
		got, err := m.Judge(stmttest.JoinOutcome{Rows: rows("0 0 0 0")}, nil)
		is.NotError(t, err)
		is.True(t, strings.Contains(got, `the engine gives the error "" and the rows [0 0 0 0], and SQLite the error "`+m.Failed+`" and the rows [] for `), got)
	})

	t.Run("should count the rows of NULLs that WHERE keeps and rejects, and the condition that decides a match", func(t *testing.T) {
		var kinds []string
		src := "select a.k, b.k from a left join b on b.g = a.g and a.h > 1 where b.k is null and a.k > 0 and b.h is null"
		got, err := planJoin(t, src, nil, joinQuery(t)).Judge(stmttest.JoinOutcome{Rows: rows("1,null 2,null 3,null")}, func(kind string) { kinds = append(kinds, kind) })
		is.NotError(t, err)
		is.Equal(t, "", got)
		for _, kind := range []string{"row of NULLs that WHERE keeps", "condition of ON on the left table alone that decides a match", "left row with a match", "left row without a match", "left join: a NULL that supplies the lookup"} {
			is.True(t, slices.Contains(kinds, kind), kind)
		}
		is.True(t, !slices.Contains(kinds, "row of NULLs that WHERE rejects"))
	})

	t.Run("should count an outer row whose lookup of an inner join is NULL, and no row of NULLs for a WHERE on the left table", func(t *testing.T) {
		for src, want := range map[string]string{
			inner: "inner join: a NULL that supplies the lookup", left + " where a.k > 0": "left row without a match",
		} {
			var kinds []string
			m := planJoin(t, src, nil, joinQuery(t))
			got, err := m.Outcome([]bool{})
			is.NotError(t, err)
			failure, err := m.Judge(got, func(kind string) { kinds = append(kinds, kind) })
			is.NotError(t, err)
			is.Equal(t, "", failure)
			is.True(t, slices.Contains(kinds, want), src)
			is.True(t, !slices.Contains(kinds, "row of NULLs that WHERE keeps"), src)
		}
	})
}

// TestJoinModel_chains has joins of three tables, whose rows SQLite gives for the statement as it is
// written too.
func TestJoinModel_chains(t *testing.T) {
	const total = " order by a.k, b.k, c.k"
	for _, src := range []string{
		"select a.k, b.k, c.k from a join b on b.g = a.g join a c on c.k = b.k",
		"select a.k, b.k, c.k from a left join b on b.g = a.g left join a c on c.k = b.k",
		"select a.k, b.k, c.k from a left join b on b.g = a.g join a c on c.g = a.g",
		"select a.k, b.k, c.k from a left join b on b.g = a.g join a c on c.k = b.k",
		"select a.k, b.k, c.k from a join b on b.g = a.g left join a c on c.k = b.k and a.h > 1",
		"select a.k, b.k, c.k from a join b on b.g = a.g left join a c on c.k = b.k and b.h > 1",
		"select a.k, b.k, c.k from a left join b on b.g = a.g join a c on c.k = a.k and b.h > 1",
		"select a.k, b.k, c.k from a left join b on b.g = a.g left join a c on c.k = b.k where b.k is null",
		"select a.k, b.k, c.k from a left join b on b.g = a.g left join a c on c.k = b.k where c.k is null and b.h >= 0",
		"select a.k, b.k, c.k from a left join b on b.g = a.g left join a c on c.k = a.h and 1 = 0",
		"select a.k, b.k, c.k from a join b on b.g = a.g join a c on c.k = a.h and null = 1",
	} {
		t.Run(src, func(t *testing.T) {
			query := joinQuery(t)
			want, err := query(src+total, nil)
			is.NotError(t, err)
			got, err := planJoin(t, src+total, nil, query).Outcome([]bool{})
			is.NotError(t, err)
			is.Equal(t, "", got.Err)
			is.EqualSlice(t, want, got.Rows)
			for i := range 8 {
				drawn := []bool{i&1 > 0, i&2 > 0, i&4 > 0}
				got, err := planJoin(t, src, nil, query).Outcome(drawn)
				is.NotError(t, err)
				var by []string
				for j, key := range []string{"a.k", "b.k", "c.k"} {
					by = append(by, key+map[bool]string{true: " desc"}[drawn[j]])
				}
				want, err := query(src+" order by "+strings.Join(by, ", "), nil)
				is.NotError(t, err)
				is.EqualSlice(t, want, got.Rows)
			}
		})
	}

	t.Run("should test each condition at the first loop that has its columns, WHERE before each ON", func(t *testing.T) {
		const from = "select a.k from a join b on b.g = a.g join a c on c.k = b.k"
		for _, tc := range []struct {
			src  string
			rows int
			// at is the start of the division that fails, or "".
			at string
		}{
			// The second row of a has h 0, and no row of b. The rows of the first one come before it.
			{from + " and 6 / a.h > 0" + total, 2, "6 /"},
			// The first row of b has h 0.
			{from + " and 6 / b.h > 0" + total, 0, "6 /"},
			{from + " and 6 / b.h > 0 where 5 / b.h > 0" + total, 0, "5 /"},
			{from + " and 6 / b.h > 0 where b.h > 0" + total, 2, ""},
			{from + " and b.h > 0 where 6 / b.h > 0" + total, 0, "6 /"},
			{"select a.k from a join b on b.g = a.g and 6 / b.h > 0 join a c on c.k = b.k and b.h > 0" + total, 0, "6 /"},
			{"select a.k from a join b on b.g = a.g and b.h > 0 join a c on c.k = b.k and 6 / b.h > 0" + total, 2, ""},
			// The second row of a finds no pair, whose ON alone tests it.
			{"select a.k from a join b on b.g = a.g left join a c on c.k = b.k and 6 / a.h > 0" + total, 4, ""},
			{"select a.k from a join b on b.g = a.g left join a c on c.k = b.k and 6 / b.h > 0" + total, 0, "6 /"},
		} {
			got, err := planJoin(t, tc.src, nil, joinQuery(t)).Outcome([]bool{})
			is.NotError(t, err)
			want := ""
			if tc.at != "" {
				want = fmt.Sprintf("%v in / (at offset %v)", stmttest.JoinDivision, strings.Index(tc.src, tc.at))
			}
			is.Equal(t, want, got.Err, tc.src)
			is.Equal(t, tc.rows, len(got.Rows), tc.src)
		}
	})

	t.Run("should name what differs, and count what a chain reaches", func(t *testing.T) {
		const src = "select a.k, b.k, c.k from a left join b on b.g = a.g left join a c on c.k = b.k"
		m := planJoin(t, src, nil, joinQuery(t))
		got, err := m.Outcome([]bool{})
		is.NotError(t, err)
		var kinds []string
		failure, err := m.Judge(got, func(kind string) { kinds = append(kinds, kind) })
		is.NotError(t, err)
		is.Equal(t, "", failure)
		for _, kind := range []string{"chain of 3 tables", "chain: left join after left join", "chain: a row of NULLs that left join gives NULLs again"} {
			is.True(t, slices.Contains(kinds, kind), kind)
		}
		wrong := got
		wrong.Rows = got.Rows[1:]
		failure, err = m.Judge(wrong, nil)
		is.NotError(t, err)
		is.True(t, strings.HasPrefix(failure, "chain of joins in the order of its loops without some rows: "), failure)
	})

	t.Run("should count what the rows of a chain reach, and not what a filter hides", func(t *testing.T) {
		const met, several = "chain: a row of NULLs that a later join meets", "chain: several matches of one row of a table in the middle"
		for _, tc := range []struct {
			src, kind string
			want      bool
		}{
			{"select a.k from a left join b on b.k = a.k and b.h > 99 join a c on c.k = a.k", met, true},
			{"select a.k from a left join b on b.k = a.k and b.h > 99 join a c on c.k = a.k where b.k is not null", met, false},
			{"select a.k from a left join b on b.k = a.k and b.h > 99 join a c on c.k = a.k and b.k is not null", met, false},
			{"select a.k from a join b on b.k = a.k join a c on c.g = b.g", several, true},
			// Each row of a finds the one row of b, which finds one row.
			{"select a.k from a join b on b.k = 1 join a c on c.k = b.k", several, false},
		} {
			m := planJoin(t, tc.src, nil, joinQuery(t))
			got, err := m.Outcome([]bool{})
			is.NotError(t, err)
			counted := false
			failure, err := m.Judge(got, func(kind string) { counted = counted || kind == tc.kind })
			is.NotError(t, err)
			is.Equal(t, "", failure)
			is.Equal(t, tc.want, counted, tc.src)
		}
	})

	t.Run("should refuse an ON that names a later table", func(t *testing.T) {
		for src, want := range map[string]string{
			"select a.k from a join b on b.g = a.g and b.h = c.h join a c on c.k = a.k":      "ON that names c, a table after its join",
			"select a.k from a left join b on b.g = a.g and b.h = c.h join a c on c.k = a.k": "ON of a left join that names c, a table after its join",
			"select a.k from a join b on b.g = a.g join a c on c.h = a.k":                    "join without a lookup on a",
		} {
			got := planJoin(t, src, nil, joinQuery(t)).Refusal()
			is.True(t, got == want, got)
		}
	})
}

func TestCall_JudgeRefusal(t *testing.T) {
	refusal := stmttest.Call{Refusal: "why", Form: "MATCH"}
	tests := []struct {
		name    string
		call    stmttest.Call
		refused string
		fails   bool
		count   int
	}{
		{"should count a refusal with the name of its form", refusal, "s4ql: not supported: MATCH (at offset 7)", false, 1},
		{"should count a refusal without an offset", refusal, "s4ql: not supported: MATCH", false, 1},
		{"should count a refusal with a part from the statement", stmttest.Call{Refusal: "why", Form: "join without a lookup on …"}, "s4ql: not supported: join without a lookup on b (at offset 7)", false, 1},
		{"should report a refusal of another form", refusal, "s4ql: not supported: BETWEEN (at offset 7)", true, 0},
		{"should report a refusal with more than its form", refusal, "s4ql: not supported: MATCH; leave it out (at offset 7)", true, 0},
		{"should take a refusal of a join whose index is missing, whatever its refusal", stmttest.Call{Refusal: "why", Form: "MATCH", Follows: "order by both keys", Lookup: "b(g)"}, "s4ql: not supported: left join without a lookup on b (at offset 7)", false, 0},
		{"should report a refusal of a join for the index of another table", stmttest.Call{Follows: "order by both keys", Lookup: "b(g)"}, "s4ql: not supported: join without a lookup on c (at offset 7)", true, 0},
		{"should report a refusal that does not come", refusal, "", true, 0},
		{"should take any outcome of a join without a refusal", stmttest.Call{}, "s4ql: not supported: a join", false, 0},
		{"should report a refusal of a join that follows a refusal", stmttest.Call{Follows: "order by both keys"}, "s4ql: not supported: a join", true, 0},
		{"should take a refusal where the index of the join can be missing", stmttest.Call{Follows: "create an index"}, "s4ql: not supported: a join", false, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			n := 0
			got := test.call.JudgeRefusal(test.refused, func(string) { n++ })
			is.Equal(t, test.fails, got != "", got)
			is.Equal(t, test.count, n)
		})
	}

	t.Run("should take the message of every refusal that the pass gives for a drawn statement", func(t *testing.T) {
		n := 0
		for _, p := range stmttest.Profiles {
			for k := range uint64(20) {
				q, err := stmttest.NewSequence(p.Seed(k))
				is.NotError(t, err)
				for range 60 + q.OpeningLen() {
					c := q.Next()
					if c.Refusal == "" {
						continue
					}
					if _, err := stmt.Check(c.Src); err != nil {
						is.Equal(t, "", c.JudgeRefusal(err.Error(), func(string) { n++ }), c.Src)
					}
				}
			}
		}
		is.True(t, n > 500, fmt.Sprint(n))
	})
}
