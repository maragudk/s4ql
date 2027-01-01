package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planWindow of the text src on the tables of [planCountDistinct].
func planWindow(t *testing.T, src string, args ...any) *stmttest.WindowModel {
	t.Helper()
	return planWindowBy(t, nil, src, args...)
}

// planWindowBy is [planWindow] of a read forced to an access.
func planWindowBy(t *testing.T, forced *stmttest.Access, src string, args ...any) *stmttest.WindowModel {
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
	m, err := stmttest.PlanWindow(q, args, tables, forced, joinQuery(t, "insert into a values (5, null, -1), (6, 7, 1)"))
	is.NotError(t, err, src)
	return m
}

func TestWindowModel_Judge(t *testing.T) {
	tests := []struct {
		name, src string
		rows, err string
		// seen is the number of rows that the window functions see, and held that of the rows of the spools.
		seen, held int
		// wrong is an outcome with a value of the window function changed, and difference what the model says of it.
		wrong, difference string
		// unsure is whether the model does not say of a row that comes again that it is given twice.
		unsure bool
	}{
		{name: "should count the rows that WHERE leaves, and not those of the LIMIT", src: "select k, count(*) over () from a where g = 1 or g is null order by k limit 2", rows: "1,4 3,4", seen: 4, held: 2,
			wrong: "1,2 3,2", difference: "window function over a table with a lower count"},
		{name: "should give the rows without ORDER BY forward", src: "select k, count(*) over () from a where g = 7", rows: "2,2 6,2", seen: 2, held: 2,
			wrong: "2,6 6,6", difference: "window function over a table with a higher count"},
		{name: "should restart the numbers at each partition, also that of NULL", src: "select k, row_number() over (partition by g order by h desc, k) from a order by k", rows: "1,2 2,2 3,1 4,1 5,2 6,1", seen: 6, held: 12,
			wrong: "1,4 2,6 3,1 4,3 5,2 6,5", difference: "window function over a table with other numbers"},
		{name: "should put NULL first in the order of a window", src: "select k, row_number() over (order by g, k) from a order by k", rows: "1,3 2,5 3,1 4,4 5,2 6,6", seen: 6, held: 12,
			wrong: "1,1 2,3 3,5 4,2 5,6 6,4", difference: "window function over a table with other numbers"},
		{name: "should hold the rows of each window once", src: "select k, row_number() over (order by k), row_number() over (order by k desc), row_number() over (order by k) from a order by k limit 1", rows: "1,1,6,1", seen: 6, held: 13,
			wrong: "1,1,1,1", difference: "window function over a table with other numbers"},
		{name: "should order by a number", src: "select k, row_number() over (order by h, k) as n from a order by n limit 3", rows: "5,1 2,2 1,3", seen: 6, held: 9,
			wrong: "2,1 5,2 1,3", difference: "window function over a table with other rows"},
		{name: "should find a row that comes twice in the place of one that LIMIT takes", src: "select k, row_number() over (order by k desc) from a order by k limit 2", rows: "1,6 2,5", seen: 6, held: 8,
			wrong: "1,7 1,6", difference: "window function over a table with a row given twice"},
		{name: "should not take two rows that look the same for one", src: "select g, row_number() over (order by k) from a order by k limit 2", rows: "1,1 7,2", seen: 6, held: 8,
			wrong: "1,1 1,4", difference: "window function over a table with other rows", unsure: true},
		{name: "should give the rows that tie by the key", src: "select k, row_number() over (order by k) from a where g = 1 or g is null order by g", rows: "3,2 5,4 1,1 4,3", seen: 4, held: 8,
			wrong: "5,4 3,2 4,3 1,1", difference: "window function over a table with its rows in another order"},
		{name: "should count the groups that HAVING leaves", src: "select g, count(*) over (), sum(h) from a group by g having count(*) > 1 order by g limit 1", rows: "null,3,1", seen: 3, held: 3,
			wrong: "null,6,1", difference: "window function over groups of a table with a higher count"},
		{name: "should find a group that comes twice in the place of one that LIMIT takes", src: "select g, count(*) over (), sum(h) from a group by g order by g limit 2", rows: "null,3,1 1,3,4", seen: 3, held: 3,
			wrong: "null,4,1 null,4,1", difference: "window function over groups of a table with a row given twice"},
		{name: "should compute the terms of a window for the rows that LIMIT leaves out", src: "select k, row_number() over (order by 6 / h, k) from a order by k limit 1", err: "s4ql: division by zero in / (at offset 38)",
			wrong: "1,1", difference: "window function over a table with other rows before its error"},
		{name: "should compute the select list for the rows alone that LIMIT leaves", src: "select 6 / h, count(*) over () from a order by k limit 1", rows: "6,6", seen: 6, held: 1,
			wrong: "6,1", difference: "window function over a table with a lower count", unsure: true},
		{name: "should give the rows before an error of the select list", src: "select 6 / h, count(*) over () from a order by k", rows: "6,6", err: "s4ql: division by zero in / (at offset 7)",
			wrong: "6,1", difference: "window function over a table with other rows before its error"},
		{name: "should read nothing for LIMIT 0", src: "select k, row_number() over (order by 6 / h, k) from a order by k limit 0"},
		{name: "should number the pairs of a join", src: "select a.k, b.k, row_number() over (order by b.k desc, a.k) from a join b on b.k = a.k order by a.k, b.k", rows: "1,1,4 2,2,3 3,3,2 4,4,1", seen: 4, held: 8,
			wrong: "1,1,1 2,2,2 3,3,3 4,4,4", difference: "window function over an inner join with other numbers"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := planWindow(t, test.src)
			judge := func(rows, err string, change map[string]string) string {
				event := map[string]string{}
				for k, v := range m.Event() {
					event[k] = v
				}
				event["statement.windows.rows"], event["statement.spool_rows"] = fmt.Sprint(test.seen), fmt.Sprint(test.held)
				for k, v := range change {
					event[k] = v
				}
				got, failed := m.Judge(stmttest.JoinOutcome{Rows: strings.Fields(rows), Err: err, Event: event}, nil)
				is.NotError(t, failed)
				return got
			}
			is.Equal(t, "", judge(test.rows, test.err, nil))
			is.True(t, strings.Contains(judge(test.rows, "another", nil), " with another error: "))
			if test.wrong != "" {
				got, _, _ := strings.Cut(judge(test.wrong, test.err, nil), ": ")
				is.Equal(t, test.difference, got)
			}
			if test.err != "" || test.held == 0 {
				return
			}
			twice := " with a row given twice: "
			if test.unsure {
				twice = " with rows too many: "
			}
			is.True(t, strings.Contains(judge(test.rows+" "+strings.Fields(test.rows)[0], "", nil), twice))
			for _, k := range []string{"statement.windows", "statement.windows.rows", "statement.spool_rows", "statement.access"} {
				is.True(t, strings.HasPrefix(judge(test.rows, "", map[string]string{k: "77"}), "the event of the window function has "+k+" "), k)
			}
		})
	}

	t.Run("should find a refusal that says more or stands at another place", func(t *testing.T) {
		m := planWindow(t, "select a.k, row_number() over (order by a.k) from a join b on b.k = a.k")
		for refused, difference := range map[string]bool{
			"row_number under an ORDER BY that can tie (at offset 12)":          false,
			"row_number under an ORDER BY that can tie; do this (at offset 12)": true,
			"row_number under an ORDER BY that can tie (at offset 7)":           true,
		} {
			got, err := m.Judge(stmttest.JoinOutcome{Refused: refused}, nil)
			is.NotError(t, err)
			is.Equal(t, difference, got != "", refused)
		}
	})

	t.Run("should read nothing under a condition with NULL, also by a forced index", func(t *testing.T) {
		for _, forced := range []*stmttest.Access{nil, {Index: "a_g"}} {
			for _, group := range []string{"g", "h > 0"} {
				m := planWindowBy(t, forced, "select count(*) over () from a where h = (select k from b where k > 90 limit 1) group by "+group)
				is.Equal(t, "none", m.Event()["statement.access"], group)
			}
		}
	})

	t.Run("should refuse a window and a LIMIT whose order can tie", func(t *testing.T) {
		const window, limit = "row_number under an ORDER BY that can tie", "LIMIT"
		for _, test := range []struct{ src, want string }{
			{"select k, row_number() over (order by g) from a", window},
			{"select a.k, row_number() over (order by a.k) from a join b on b.k = a.k", window},
			{"select k, row_number() over (partition by g order by k) as n from a order by n limit 1", limit},
			{"select k, row_number() over (partition by g + 1 order by k) as n from a order by n, g limit 1", limit},
			{"select k, count(*) over () from a limit 1", limit},
			{"select k, count(*) over () from a order by k limit 1", ""},
			{"select k, row_number() over (partition by g order by k) as n from a order by n, g limit 1", ""},
			{"select k, row_number() over (order by g, k) as n from a order by n limit 1", ""},
		} {
			got := planWindow(t, test.src).Refusal()
			is.True(t, strings.HasPrefix(got, test.want) && (got == "") == (test.want == ""), test.src+": "+got)
		}
	})

	t.Run("should not hold an IN of a subquery", func(t *testing.T) {
		s, err := stmt.Check("select k, count(*) over () from a where k in (select k from a)")
		is.NotError(t, err)
		columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}}
		_, err = stmttest.PlanWindow(s.(*stmt.Select), nil, []stmttest.JoinTable{{Columns: columns, Others: func(stmt.Name) stmttest.JoinTable { return stmttest.JoinTable{Columns: columns} }}}, nil, joinQuery(t, "insert into a values (7, 1, 1)"))
		is.True(t, err != nil)
	})
}
