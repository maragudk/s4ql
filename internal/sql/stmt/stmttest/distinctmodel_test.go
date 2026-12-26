package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planDistinct of the text src on the tables of [joinQuery].
func planDistinct(t *testing.T, src string, args ...any) *stmttest.DistinctModel {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	q := s.(*stmt.Select)
	table := func(name string) stmttest.JoinTable {
		return stmttest.JoinTable{
			Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
			Indexes: []stmttest.TableIndex{{Name: name + "_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
		}
	}
	tables := []stmttest.JoinTable{table(q.Table.Value)}
	for _, j := range q.Joins {
		tables = append(tables, table(j.Table.Value))
	}
	// a has g 1, 7, NULL, 1, and h 1, 0, 2, 3.
	m, err := stmttest.PlanDistinct(q, args, tables, nil, joinQuery(t, "insert into a values (5, null, -1), (6, 7, 1)"))
	is.NotError(t, err, src)
	return m
}

func TestDistinctModel_Outcome(t *testing.T) {
	tests := []struct {
		name, src      string
		drawn          bool
		rows, err      string
		compared, kept int
	}{
		{name: "should give the rows of an index that holds equal ones side by side", src: "select distinct g from a", rows: "null 1 7", compared: 6, kept: 3},
		{name: "should turn the index where no ORDER BY needs a direction", src: "select distinct g from a", drawn: true, rows: "7 1 null", compared: 6, kept: 3},
		{name: "should not turn an index that delivers the ORDER BY", src: "select distinct g from a order by g desc", rows: "7 1 null", compared: 6, kept: 3},
		{name: "should stop a delivered order at the LIMIT", src: "select distinct g from a order by g limit 2", rows: "null 1", compared: 3, kept: 2},
		{name: "should sort what no key delivers", src: "select distinct h from a", rows: "-1 0 1 2 3", compared: 6, kept: 5},
		{name: "should turn the columns that tie alone", src: "select distinct g, h > 0 as n from a order by n", drawn: true, rows: "7,0 null,0 7,1 1,1 null,1", compared: 6, kept: 5},
		{name: "should order by an alias after a *", src: "select distinct b.*, 0 - a.h as n from a join b on b.k = a.g order by n, 1", rows: "1,1,0,-3 1,1,0,-1", compared: 2, kept: 2},
		{name: "should compare every row before the LIMIT of a sort", src: "select distinct h from a order by h desc limit 2", rows: "3 2", compared: 6, kept: 5},
		{name: "should take the zeros of both signs as equal", src: "select distinct h * 0.0 from a", rows: "0", compared: 6, kept: 1},
		{name: "should give the rows before an error of a delivered order", src: "select distinct k, 6 / h from a", rows: "1,6", err: stmttest.JoinDivision, compared: 1, kept: 1},
		{name: "should give an error before every row of a sort", src: "select distinct 6 / h from a", err: stmttest.JoinDivision, compared: 1, kept: 1},
		{name: "should pass by an error after the LIMIT of a delivered order", src: "select distinct k, 6 / h from a order by k limit 1", rows: "1,6", compared: 1, kept: 1},
		{name: "should give one row for a value", src: "select distinct 7 from a", rows: "7", compared: 6, kept: 1},
		{name: "should drop the duplicates of a join, whose row of NULLs equals another", src: "select distinct b.g from a left join b on b.g = a.g", rows: "null 1", compared: 8, kept: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, compared, kept, err := planDistinct(t, test.src).Outcome(test.drawn)
			is.NotError(t, err)
			is.Equal(t, test.rows, strings.Join(got.Rows, " "))
			is.Equal(t, test.err, kindOfError(got.Err))
			is.Equal(t, fmt.Sprint(test.compared, test.kept), fmt.Sprint(compared, kept))
		})
	}
}

func TestDistinctModel_Refusal(t *testing.T) {
	const ties, unordered = "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; ", "LIMIT on SELECT DISTINCT without ORDER BY; "
	tests := []struct{ name, src, want string }{
		{"should refuse an order outside the list", "select distinct g from a order by h", "ORDER BY h outside the list of SELECT DISTINCT; "},
		{"should take an order of the whole list", "select distinct g, h from a order by h, g limit 1", ""},
		{"should refuse a LIMIT whose order misses a column", "select distinct g, h from a order by h limit 1", ties},
		{"should refuse a LIMIT whose order misses several columns", "select distinct * from a order by g limit 1", ties},
		{"should take an order of the key", "select distinct k, g, h + 1 from a order by k limit 1", ""},
		{"should ask for an order", "select distinct g from a limit 1", unordered},
		{"should call an order of values alone one that can tie", "select distinct 7 as n, g from a order by n limit 1", ties},
		{"should ask for an order of an expression", "select distinct h + 1 as n from a limit 1", unordered},
		{"should ask a join for the columns of the table whose key is missing", "select distinct a.k, b.h from a join b on b.g = a.g order by a.k limit 1", ties},
		{"should take an order of one expression in two spellings", "select distinct a.g + 1, g + 1 from a order by a.g + 1 limit 1", ""},
		{"should take an order in another spelling than that of the list", "select distinct g + 1 from a order by a.g + 1 limit 1", ""},
		{"should take values without an order", "select distinct 7 from a limit 1", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := planDistinct(t, test.src).Refusal()
			is.Equal(t, test.want, got)
			is.Equal(t, test.want != "", stmttest.DistinctRefusal("s4ql: not supported: "+got))
		})
	}
}

func TestDistinctModel_Refusal_twice(t *testing.T) {
	t.Run("should refuse a column or a result column that the ORDER BY names twice after a *, and take an expression that it repeats", func(t *testing.T) {
		for src, want := range map[string]string{
			"select distinct *, 0 - k as n from a order by n, 4":                  "column named twice in ORDER BY; leave out the later one",
			"select distinct *, g as n from a order by 2, n":                      "column named twice in ORDER BY; leave out the later one",
			"select distinct *, 0 - g as n, 0 - g as m from a order by n, m":      "",
			"select distinct 0 - g, 0 - g as n from a order by 0 - g, n":          "",
			"select distinct a.* from a join b on b.k = a.k order by b.h, a.k, 1": "column named twice in ORDER BY; leave out the later one",
			"select distinct a.* from a join b on b.k = a.k order by b.h, a.k":    "ORDER BY b.h outside the list of SELECT DISTINCT; ",
			"select distinct 0 - g as n from a order by n, 0 - g":                 "",
		} {
			is.Equal(t, want, planDistinct(t, src).Refusal(), src)
		}
	})
}

func TestDistinctModel_Judge(t *testing.T) {
	event := func(more ...string) map[string]string {
		e := map[string]string{"statement.access": "index", "statement.index": "a_g", "statement.order": "delivered", "statement.direction": "forward", "statement.distinct.rows": "6"}
		for i := 0; i < len(more); i += 2 {
			e[more[i]] = more[i+1]
		}
		return e
	}
	tests := []struct {
		name string
		got  stmttest.JoinOutcome
		want string
	}{
		{"should take the rows of the model with its event", stmttest.JoinOutcome{Rows: []string{"null", "1", "7"}, Event: event()}, ""},
		{"should find a duplicate", stmttest.JoinOutcome{Rows: []string{"null", "1", "1", "7"}, Event: event()}, "DISTINCT over a table in delivered order with rows too many: "},
		{"should find a row that is missing", stmttest.JoinOutcome{Rows: []string{"null", "7"}, Event: event()}, "DISTINCT over a table in delivered order without some rows: "},
		{"should find an order that the event does not name", stmttest.JoinOutcome{Rows: []string{"7", "1", "null"}, Event: event()}, "DISTINCT over a table in delivered order with its rows in another order: "},
		{"should find an error", stmttest.JoinOutcome{Err: stmttest.JoinDivision, Event: event()}, "DISTINCT over a table in delivered order with another error: "},
		{"should find a refusal", stmttest.JoinOutcome{Refused: "DISTINCT", Event: event()}, "the engine refuses the DISTINCT with "},
		{"should find another number of rows that were compared", stmttest.JoinOutcome{Rows: []string{"null", "1", "7"}, Event: event("statement.distinct.rows", "3")}, `the event of the DISTINCT has statement.distinct.rows "3", and the model "6"`},
		{"should find another order in the event", stmttest.JoinOutcome{Rows: []string{"null", "1", "7"}, Event: event("statement.order", "sorted")}, `the event of the DISTINCT has statement.order "sorted", and the model "delivered"`},
		{"should find a direction that is missing", stmttest.JoinOutcome{Rows: []string{"null", "1", "7"}, Event: event("statement.direction", "")}, `the event of the DISTINCT has statement.direction "", and the model "forward or backward"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := planDistinct(t, "select distinct g from a").Judge(test.got, nil)
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, test.want) && (got == "") == (test.want == ""), got)
		})
	}

	t.Run("should count what a statement reached", func(t *testing.T) {
		counts := map[string]int{}
		got, err := planDistinct(t, "select distinct g from a").Judge(stmttest.JoinOutcome{Rows: []string{"null", "1", "7"}, Event: event()}, func(kind string) { counts[kind]++ })
		is.NotError(t, err)
		is.Equal(t, "", got)
		is.Equal(t, 1, counts["DISTINCT over a table: duplicates dropped"])
		is.Equal(t, 1, counts["duplicate with a NULL"])
		is.Equal(t, 0, counts["duplicate apart from its first row"])
	})
}

func TestPlanDistinct(t *testing.T) {
	for _, test := range []struct{ name, src string }{
		{"should not hold a statement without DISTINCT", "select g from a"},
		{"should not hold a subquery that groups", "select distinct g from a where k = (select count(*) from b group by k)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}}
			_, err = stmttest.PlanDistinct(s.(*stmt.Select), nil, []stmttest.JoinTable{{Columns: columns}}, nil, joinQuery(t))
			is.True(t, err != nil)
		})
	}
}
