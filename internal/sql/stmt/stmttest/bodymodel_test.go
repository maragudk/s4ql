package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planBody of the text src on the tables of [joinQuery].
func planBody(t *testing.T, src string, args ...any) *stmttest.BodyModel {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	table := func(n stmt.Name) stmttest.JoinTable {
		return stmttest.JoinTable{
			Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
			Indexes: []stmttest.TableIndex{{Name: n.Value + "_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
		}
	}
	m, err := stmttest.PlanBody(s.(*stmt.Select), args, table, nil, joinQuery(t))
	is.NotError(t, err, src)
	return m
}

func TestBodyModel_Outcome(t *testing.T) {
	backward := map[string]string{"statement.direction": "backward", "statement.bodies.direction": "backward"}
	tests := []struct {
		name, src string
		event     map[string]string
		rows, err string
	}{
		{name: "should give the rows of a merged body", src: "with x as (select k, h from a where h > 0) select k from x where h < 3", rows: "1 3"},
		{name: "should turn the table of a merged body", src: "select k from (select k from a) as x", event: backward, rows: "4 3 2 1"},
		{name: "should turn the table of a streamed body", src: "select k from (select distinct k from a) as x", event: backward, rows: "4 3 2 1"},
		{name: "should give the row of a DISTINCT in the order of a condition before the error of a later row", src: "select distinct h from (select k, h from a where 6 / (k - 4) < 7) as x where h = 1 order by h limit 2", rows: "1", err: stmttest.JoinDivision},
		{name: "should turn the table of a DISTINCT in the order of a condition, whose first row then fails", src: "select distinct h from (select k, h from a where 6 / (k - 4) < 7) as x where h = 1 order by h", event: backward, err: stmttest.JoinDivision},
		{name: "should not turn the table of a DISTINCT under a LIMIT", src: "select distinct h from (select k, h from a where 6 / (k - 4) < 7) as x where h = 1 order by h limit 2", event: backward, rows: "1", err: stmttest.JoinDivision},
		{name: "should not turn the table of a body under an aggregate", src: "select max(z) from (select distinct k, (k - 2) * -0.0 as z from a) as x", event: backward, rows: "0"},
		{name: "should test the conditions around a body after its LIMIT", src: "select k from (select k, h from a order by k limit 2) as x where h <> 1", rows: "2"},
		{name: "should test the conditions around a body after its groups", src: "select g, n from (select g, count(*) as n from a group by g) as x where n > 1", rows: "1,2"},
		{name: "should name the columns by their place", src: "with x(h, k) as (select k, h from a) select h, k from x where k = 0", rows: "2,0"},
		{name: "should read a body in place of the table whose name it has", src: "with a as (select k, h from b where k > 2), y as (select h from a) select h from y", rows: "6 7"},
		{name: "should not compute a column of a merged body that nothing uses", src: "select k from (select k, 6 / h as n from a) as x", rows: "1 2 3 4"},
		{name: "should compute every column of a streamed body", src: "select k from (select k, 6 / h as n from a order by k limit 4) as x", rows: "1", err: stmttest.JoinDivision},
		{name: "should test the conditions of a merged body first", src: "select k from (select k, h from a where h > 0) as x where 6 / h > 2", rows: "1 3"},
		{name: "should give the error of a body before that of its row around it", src: "select 6 / (k - 2) as m from (select k, 6 / h as n from a order by k limit 4) as x", rows: "-6", err: stmttest.JoinDivision},
		{name: "should not run a body under LIMIT 0", src: "select k from (select k, 6 / h as n from a order by k limit 4) as x limit 0"},
		{name: "should run a body under an EXISTS that finds nothing", src: "select k from (select k, 6 / h as n from a order by k limit 4) as x where exists (select 1 from b where k = 99)", err: stmttest.JoinDivision},
		{name: "should run a body under a DISTINCT and an EXISTS that finds nothing", src: "select distinct k from (select k, 6 / h as n from a order by k limit 4) as x where exists (select 1 from b where k = 99)", err: stmttest.JoinDivision},
		{name: "should run a body under a false condition with a subquery", src: "select k from (select k, 6 / h as n from a order by k limit 4) as x where (select max(k) from b) = 99", err: stmttest.JoinDivision},
		{name: "should not run a body under a false condition between values", src: "select k from (select k, 6 / h as n from a order by k limit 4) as x where 1 = 2"},
		{name: "should give the row of a DISTINCT of values alone before the error of a body", src: "select distinct 1 from (select k, 6 / h as n from a order by k limit 4) as x", rows: "1", err: stmttest.JoinDivision},
		{name: "should not reach the error of a body under a DISTINCT of values alone with a LIMIT", src: "select distinct 1 from (select k, 6 / h as n from a order by k limit 4) as x limit 1", rows: "1"},
		{name: "should test HAVING on a term of the groups after the conditions of a merged join", src: "select n, count(*) as c from (select 6 / a.h as n from a join b on b.k = a.k where b.k > 2) as x group by n having n is not null", rows: "2,1 3,1"},
		{name: "should hold a division in the values of merged bodies three deep", src: "select 6 / (n - 2) + 1 as m from (select 6 / (n - 2) as n from (select 6 / (h - 2) as n from a where k = 1)) as x", rows: "-2"},
		{name: "should rank the groups of a body by an aggregate under a LIMIT, with a value that can fail", src: "select n from (select g, sum(h) as n from a group by g order by count(*) desc, g limit 1) as x", rows: "4"},
		{name: "should keep an OR of a merged body one condition beside that of the select", src: "select k from (select k, h from a where k = 1 or k = 2) as x where h > 0 and k < 9 or k = 3", rows: "1"},
		{name: "should test an OR around a streamed body with its values", src: "select k from (select k, h as n from a order by k limit 3) as x where n = 0 or n = 2", rows: "2 3"},
		{name: "should not compute the second side of an OR of a merged body where the first is true", src: "select k from (select k, 6 / h as n from a) as x where k = 2 or n = 6", rows: "1 2"},
		{name: "should read a body whole for the ORDER BY of a DISTINCT of values alone", src: "select distinct 1 as g from (select k, 6 / h as n from a order by k limit 4) as x order by g limit 1", err: stmttest.JoinDivision},
		{name: "should give the error of a body before the rows of a DISTINCT of its columns", src: "select distinct k from (select k, 6 / h as n from a order by k limit 4) as x", err: stmttest.JoinDivision},
		{name: "should give the first row of each partition of a body", src: "select k, g from (select k, g, row_number() over (partition by g order by h desc, k desc) as rn from a) as x where rn = 1 order by k", rows: "2,7 3,null 4,1"},
		{name: "should not merge a condition into a body with a window function", src: "select k, rn from (select k, h, row_number() over (order by k) as rn from a) as x where h = 2 order by k", rows: "3,3"},
		{name: "should count the rows of a body before the LIMIT around it", src: "select k, total from (select k, count(*) over () as total from a where k > 1) as x order by k limit 1", rows: "2,3"},
		{name: "should count the rows of a body that the conditions around it leave", src: "select k, count(*) over () as total from (select k, h from a order by k limit 3) as x where h > 0 order by k", rows: "1,2 3,2"},
		{name: "should number the groups of a body", src: "select g, row_number() over (order by n desc, g) as pos from (select g, count(*) as n from a group by g) as x order by pos", rows: "1,1 null,2 7,3"},
		{name: "should count the groups over a body", src: "select g, count(*) over () from (select k, g from a order by k limit 4) as x group by g order by g limit 1", rows: "null,3"},
		{name: "should give the error of a body before the first number around it", src: "select k, row_number() over (order by k) from (select k, 6 / h as n from a order by k limit 4) as x", err: stmttest.JoinDivision},
		{name: "should compute a term of a window for every row before it gives one", src: "select k from (select k, row_number() over (order by 6 / h, k) as rn from a) as x where rn = 1", err: stmttest.JoinDivision},
		{name: "should run a body under a comparison with NULL", src: "select k from (select k, 6 / h as n from a order by k limit 4) as x where k = null", err: stmttest.JoinDivision},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, _, err := planBody(t, test.src).Outcome(test.event)
			is.NotError(t, err)
			is.Equal(t, test.rows, strings.Join(got.Rows, " "))
			is.Equal(t, test.err, kindOfError(got.Err))
		})
	}
}

func TestBodyModel_Outcome_group(t *testing.T) {
	const src = "select n from (select g, min(6 / (k - 1)) as n from a where 6 / (k - 4) < 7 group by g) as x"
	for _, test := range []struct {
		name       string
		descending bool
		operator   string
	}{
		{"should fail first at the first row of a group by its index", false, "6 / (k - 1)"},
		{"should fail first at the first row of a group by its index that turns the primary key", true, "6 / (k - 4)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			table := func(stmt.Name) stmttest.JoinTable {
				return stmttest.JoinTable{
					Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
					Indexes: []stmttest.TableIndex{{Name: "a_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}, {Position: 0, Descending: test.descending}}}},
				}
			}
			m, err := stmttest.PlanBody(s.(*stmt.Select), nil, table, nil, joinQuery(t))
			is.NotError(t, err)
			got, _, err := m.Outcome(nil)
			is.NotError(t, err)
			is.True(t, strings.HasSuffix(got.Err, fmt.Sprintf("(at offset %v)", strings.Index(src, test.operator))), got.Err)
		})
	}
}

func TestBodyModel_Outcome_rankedGroups(t *testing.T) {
	const src = "select g, count(*) from (select k, g, h from a) as x group by %v having 6 / (max(k) - 2) > -9 and 6 / (max(k) - 4) > -9 order by count(*), %v"
	for _, test := range []struct{ name, group, by, operator string }{
		{"should fail first in the last group of an index that the ORDER BY turns", "g", "g desc", "6 / (max(k) - 2)"},
		{"should fail first in the first group of an index", "g", "g", "6 / (max(k) - 4)"},
		{"should fail first in the last of sorted groups that the ORDER BY turns", "g + 0", "g + 0 desc", "6 / (max(k) - 2)"},
		{"should fail first in the first of sorted groups", "g + 0", "g + 0", "6 / (max(k) - 4)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := strings.Replace(fmt.Sprintf(src, test.group, test.by), "select g", "select "+test.group, 1)
			got, _, err := planBody(t, src).Outcome(nil)
			is.NotError(t, err)
			is.True(t, strings.HasSuffix(got.Err, fmt.Sprintf("(at offset %v)", strings.Index(src, test.operator))), got.Err)
		})
	}
}

func TestBodyModel_Result(t *testing.T) {
	for _, test := range []struct {
		name, src string
		early     bool
	}{
		{"should fail before a row by a constant of the select around the bodies", "select k from (select distinct k from a) as x where k > 1 / 0", true},
		{"should fail at a row by a constant of a streamed body", "select k from (select distinct k from a where k > 1 / 0) as x", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, early, err := planBody(t, strings.ReplaceAll(test.src, "1 / 0", "1 / ?"), int64(0)).Result(nil)
			is.NotError(t, err)
			is.Equal(t, stmttest.JoinDivision, kindOfError(got.Err))
			is.Equal(t, test.early, early)
		})
	}
}

func TestBodyModel_Refusal(t *testing.T) {
	const ties = "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"
	for _, test := range []struct{ name, src, want string }{
		{"should take a LIMIT ordered by the key", "select h from (select distinct k, h from a) as x order by k limit 1", ""},
		{"should take a LIMIT ordered by the terms of the groups", "select n from (select g, h, count(*) as n from a group by g, h) as x order by h, g limit 1", ""},
		{"should take a LIMIT over one row", "select n from (select count(*) as n from a) as x limit 1", ""},
		{"should refuse a LIMIT that misses a term", "select n from (select g, h, count(*) as n from a group by g, h) as x order by h limit 1", ties},
		{"should take a LIMIT ordered by a number of the select itself", "select k, row_number() over (order by g, k) as n from (select k, g from a order by k limit 3) as x order by n limit 1", ""},
		{"should refuse a LIMIT ordered by the number of a body", "select k from (select k, row_number() over (partition by g order by k) as rn from a) as x order by rn limit 1", ties},
		{"should refuse a window whose order misses a term", "select n, row_number() over (order by n) from (select g, count(*) as n from a group by g) as x", "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window"},
		{"should take a window whose partition is the key", "select n, row_number() over (partition by g order by n) from (select g, count(*) as n from a group by g) as x", ""},
		{"should refuse a LIMIT over a body that does not show its key", "select h from (select h from a) as x order by h limit 1", ties},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := planBody(t, test.src).Refusal()
			is.True(t, strings.HasPrefix(got, test.want) && (got == "") == (test.want == ""), got)
		})
	}
}

func TestBodyModel_Judge(t *testing.T) {
	event := func(more ...string) map[string]string {
		e := map[string]string{"statement.access": "index", "statement.index": "a_g", "statement.bodies": "streamed", "statement.bodies.rows": "3", "statement.bodies.direction": "forward"}
		for i := 0; i < len(more); i += 2 {
			e[more[i]] = more[i+1]
		}
		return e
	}
	rows := []string{"1,2", "7,1"}
	tests := []struct {
		name string
		got  stmttest.JoinOutcome
		want string
	}{
		{"should take the rows of the model with its event", stmttest.JoinOutcome{Rows: rows, Event: event()}, ""},
		{"should find a row that is missing", stmttest.JoinOutcome{Rows: rows[:1], Event: event()}, "a select over a streamed body without some rows: "},
		{"should find a row too many", stmttest.JoinOutcome{Rows: []string{"null,1", "1,2", "7,1"}, Event: event()}, "a select over a streamed body with rows too many: "},
		{"should find an order that the event does not name", stmttest.JoinOutcome{Rows: []string{"7,1", "1,2"}, Event: event()}, "a select over a streamed body with its rows in another order: "},
		{"should find an error", stmttest.JoinOutcome{Err: stmttest.JoinDivision, Event: event()}, "a select over a streamed body with another error: "},
		{"should find a refusal", stmttest.JoinOutcome{Refused: "WITH clause", Event: event()}, `the engine refuses the select with "WITH clause", and the rules with ""`},
		{"should find a body that runs in another way", stmttest.JoinOutcome{Rows: rows, Event: event("statement.bodies", "merged")}, `the event of the select over a body has statement.bodies "merged", and the model "streamed"`},
		{"should find another number of rows", stmttest.JoinOutcome{Rows: rows, Event: event("statement.bodies.rows", "2")}, `the event of the select over a body has statement.bodies.rows "2", and the model "3"`},
		{"should find a direction that is missing", stmttest.JoinOutcome{Rows: rows, Event: event("statement.bodies.direction", "")}, `the event of the select over a body has statement.bodies.direction "", and the model `},
	}
	const src = "select g, n from (select g, count(*) as n from a group by g) as x where g is not null"
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := planBody(t, src).Judge(test.got, nil)
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, test.want) && (got == "") == (test.want == ""), got)
		})
	}

	t.Run("should take the refusal of the groups of a body that SQLite merges beside a max, and of no other", func(t *testing.T) {
		refused := stmttest.JoinOutcome{Refused: stmttest.MixedZeros}
		for src, want := range map[string]string{
			"select z, max(k) from (select k, (h - 1) * 0.0 as z, 1 as one from a where k < 3) as x group by z":     "",
			"select z, max(k) from (select k, (h - 1) * 0.0 as z from a order by k limit 9) as x group by z":        "the engine refuses the select with ",
			"select z, max(k) from (select k, (h - 1) * 0.0 as z from a where k < 3) as x group by z":               "the engine refuses the select with ",
			"select h, max(k) from (select k, h, 1 as one from a where k < 3) as x group by h":                      "the engine refuses the select with ",
			"select g, max(k) from (select k, g, 1 as one from a) as x group by g":                                  "the engine refuses the select with ",
			"select z, min(k), max(k), min(k2) from (select k, k as k2, (h - 1) * 0.0 as z from a) as x group by z": "",
			"select z, count(k) from (select k, (h - 1) * 0.0 as z, 1 as one from a where k < 3) as x group by z":   "the engine refuses the select with ",
		} {
			got, err := planBody(t, src).Judge(refused, nil)
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, want) && (got == "") == (want == ""), src, got)
		}
	})

	t.Run("should ask for the refusal where a merge makes one of two terms, and nowhere else", func(t *testing.T) {
		tests := []struct {
			src, row string
			args     []any
			want     bool
		}{
			{"select max(k) from (select k, (k - 2) * 0.0 as z, (k - 2) * 0.0 as z2 from a) as x group by z, z2", "4", nil, true},
			{"select max(k) from (select k from a order by k limit 9) as x group by (k - 2) * 0.0, (k - 2) * 0.00", "4", nil, false},
			{"select max(k), max(k2) from (select k, k as k2 from a) as x group by (k - 2) * 0.0", "4,4", nil, false},
			{"select max(k), max(x.k) from (select k from a) as x group by (k - 2) * 0.0", "4,4", nil, false},
			{"select max(k) from (select k, k - k as x, k - k as y from a) as x group by x, y, case when k = 1 then -? else 0.0 end", "4", []any{0.0}, false},
		}
		for _, test := range tests {
			got, err := planBody(t, test.src, test.args...).Judge(stmttest.JoinOutcome{Rows: []string{test.row}}, nil)
			is.NotError(t, err)
			is.Equal(t, test.want, strings.HasPrefix(got, "a select over a body that is not refused, whose groups have zeros of both signs: "), test.src, got)
		}
	})

	t.Run("should not know the rows of a body under a DISTINCT of values alone whose first row alone is read", func(t *testing.T) {
		const src = "select distinct 1 from (select k from a order by k limit 2) as x where k > 0"
		e := map[string]string{"statement.access": "full_scan", "statement.order": "delivered", "statement.bodies": "streamed", "statement.bodies.rows": "1"}
		got, err := planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"1"}, First: true, Event: e}, nil)
		is.NotError(t, err)
		is.Equal(t, "", got)
		// Read to its end, it takes both.
		got, err = planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"1"}, Event: e}, nil)
		is.NotError(t, err)
		is.Equal(t, `the event of the select over a body has statement.bodies.rows "1", and the model "2"`, got)
	})

	t.Run("should not know the rows of a body under a DISTINCT that is a body itself whose first row alone is read", func(t *testing.T) {
		const src = "select v from (select distinct 1 as v from (select k from a order by k limit 2) as x where k > 0) as y"
		e := map[string]string{"statement.access": "full_scan", "statement.bodies": "streamed,streamed", "statement.bodies.rows": "2"}
		got, err := planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"1"}, First: true, Event: e}, nil)
		is.NotError(t, err)
		is.Equal(t, "", got)
	})

	t.Run("should not take a body for read to its end by a select that takes the last row of one around it", func(t *testing.T) {
		const src = "select one + 1 as z from (select k, 1 as one from (select k from a order by k limit 2) as x where k < 2) as y"
		e := map[string]string{"statement.access": "full_scan", "statement.bodies": "streamed,streamed", "statement.bodies.rows": "2"}
		got, err := planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"2"}, First: true, Event: e}, nil)
		is.NotError(t, err)
		is.Equal(t, "", got)
	})

	t.Run("should know the rows of a body under groups of which the first is read and the next fails", func(t *testing.T) {
		const src = "select v from (select sum(6 / h) as v from (select k, h from a order by k limit 2) as x group by k order by k limit 2) as y"
		e := map[string]string{"statement.access": "full_scan", "statement.bodies": "streamed,streamed", "statement.bodies.rows": "2"}
		got, err := planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"6"}, First: true, Event: e}, nil)
		is.NotError(t, err)
		is.Equal(t, `the event of the select over a body has statement.bodies.rows "2", and the model "3"`, got)
	})

	t.Run("should know the numbers of the rows that the window functions of a body and around it see", func(t *testing.T) {
		const src = "select k, count(*) over () as n from (select k, h, row_number() over (order by k desc) as rn from a) as x where rn < 3 order by k"
		e := map[string]string{"statement.access": "full_scan", "statement.order": "sorted", "statement.bodies": "streamed", "statement.bodies.rows": "4", "statement.bodies.direction": "backward", "statement.windows": "2", "statement.windows.rows": "6"}
		counts := map[string]int{}
		got, err := planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"3,2", "4,2"}, Event: e}, func(kind string) { counts[kind]++ })
		is.NotError(t, err)
		is.Equal(t, "", got)
		is.Equal(t, 1, counts["streamed body with a window function"], fmt.Sprint(counts))
		e["statement.windows.rows"] = "8"
		got, err = planBody(t, src).Judge(stmttest.JoinOutcome{Rows: []string{"3,2", "4,2"}, Event: e}, nil)
		is.NotError(t, err)
		is.Equal(t, `the event of the select over a body has statement.windows.rows "8", and the model "6"`, got)
	})

	t.Run("should compute the columns of a merged body that a select with a window function names for every row, and not those of the innermost window", func(t *testing.T) {
		const body = " from (select k, 6 / h as b from a) as x order by k"
		for src, carried := range map[string]string{
			"select k, coalesce(k, b) as c, count(*) over () as n" + body:                                                       "1",
			"select k, count(*) over () as n, row_number() over (partition by coalesce(k, b) order by k) as r" + body:           "",
			"select k, row_number() over (partition by coalesce(k, b) order by k) as r, count(*) over () as n" + body:           "1",
			"select k, row_number() over (partition by coalesce(k, b) order by k) as r, count(*) over () as n" + body + ", r":   "1",
			"select k, row_number() over (partition by coalesce(k, b) order by k) as r" + body + ", r":                          "1",
			"select k, row_number() over (partition by coalesce(k, b) order by k) as r" + body:                                  "",
			"select k, row_number() over (order by k) as n, row_number() over (order by coalesce(k, b), k) as r" + body + ", n": "1",
			"select k, row_number() over (order by k) as n, row_number() over (order by coalesce(k, b), k) as r" + body + ", r": "",
		} {
			want, _, err := planBody(t, src).Result(map[string]string{})
			is.NotError(t, err, src)
			// h holds a 0 in one row, whose quotient no expression around it reads.
			is.Equal(t, carried == "1", strings.HasPrefix(want.Err, "s4ql: division by zero in /"), src+": "+want.Err)
			is.Equal(t, carried == "1", len(want.Rows) == 0, src)
		}
	})

	t.Run("should count what a statement reached", func(t *testing.T) {
		counts := map[string]int{}
		got, err := planBody(t, src).Judge(stmttest.JoinOutcome{Rows: rows, Event: event()}, func(kind string) { counts[kind]++ })
		is.NotError(t, err)
		is.Equal(t, "", got)
		is.Equal(t, 1, counts["body streamed"], fmt.Sprint(counts))
		is.Equal(t, 1, counts["streamed body with GROUP BY"], fmt.Sprint(counts))
		is.Equal(t, 1, counts["condition that drops rows of a streamed body with GROUP BY"], fmt.Sprint(counts))
	})
}
