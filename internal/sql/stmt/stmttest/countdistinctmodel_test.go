package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planCountDistinct of the text src on the tables a and b of [joinQuery], of which a has
// g 1, 7, NULL, 1, NULL, 7 and h 1, 0, 2, 3, -1, 1.
func planCountDistinct(t *testing.T, src string, args ...any) *stmttest.CountDistinctModel {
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
	m, err := stmttest.PlanCountDistinct(q, args, tables, nil, joinQuery(t, "insert into a values (5, null, -1), (6, 7, 1)", "insert into b values (10, 40, 9223372036854775807), (11, 40, 1), (12, 40, -1)"))
	is.NotError(t, err, src)
	return m
}

func TestCountDistinctModel_Judge(t *testing.T) {
	tests := []struct {
		name, src string
		direction string
		rows, err string
		spooled   int
	}{
		{name: "should leave NULL and duplicates out", src: "select count(distinct g), count(g), count(*) from a", rows: "2,4,6", spooled: 2},
		{name: "should give 0 for no row", src: "select count(distinct g) from a where k > 9", rows: "0"},
		{name: "should give 0 for NULL alone", src: "select count(distinct null) from a", rows: "0"},
		{name: "should take the zeros of both signs as equal", src: "select count(distinct h * 0.0) from a", rows: "1", spooled: 1},
		{name: "should hold the values of several of them", src: "select count(distinct g), count(distinct h) from a", rows: "2,5", spooled: 7},
		{name: "should hold the values of the same one once", src: "select count(distinct h), count(distinct h) + 1 from a", rows: "5,6", spooled: 5},
		{name: "should count each group of an index on its own", src: "select g, count(distinct h) from a group by g", direction: "forward", rows: "null,2 1,2 7,2", spooled: 2},
		{name: "should turn the groups", src: "select g, count(distinct h) from a group by g", direction: "backward", rows: "7,2 1,2 null,2", spooled: 2},
		{name: "should add the rows of a sort", src: "select h, count(distinct g) from a group by h order by h", rows: "-1,0 0,1 1,2 2,0 3,1", spooled: 2},
		{name: "should test it in HAVING", src: "select h from a group by h having count(distinct g) > 1 order by h", rows: "1", spooled: 2},
		{name: "should order by it", src: "select h from a group by h order by count(distinct g) desc, h", rows: "1 0 3 -1 2", spooled: 7},
		{name: "should keep the winners of a LIMIT", src: "select h from a group by h order by count(distinct g) desc, h limit 1", rows: "1", spooled: 3},
		{name: "should fail on the first group that is read, whatever the draw, where it orders by it", src: "select g from a group by g order by count(distinct 6 / h), count(distinct 4 / (h - 3))", direction: "backward", err: "s4ql: division by zero in / (at offset 74)"},
		{name: "should fail on the first group of a sort by the groups, whatever the draw, where it orders by it", src: "select g + 1 from a group by g + 1 order by count(distinct 6 / h), count(distinct 4 / (h - 3))", direction: "backward", err: "s4ql: division by zero in / (at offset 82)"},
		{name: "should give no row before the error of a later group where it orders by it", src: "select g, 6 / (count(distinct k) - 1) from a where k <> 4 group by g order by count(distinct k), g", err: "s4ql: division by zero in / (at offset 10)"},
		{name: "should give the error of a result before that of a term of ORDER BY", src: "select g, 6 / (count(*) - 2) from a group by g order by 7 / (count(distinct h) - 2), g", err: "s4ql: division by zero in / (at offset 10)"},
		{name: "should give the error of a term of ORDER BY that is a result after the other results", src: "select g, 7 / (count(distinct h) - 2), 6 / (count(*) - 2) from a group by g order by 7 / (count(distinct h) - 2), g", err: "s4ql: division by zero in / (at offset 39)"},
		{name: "should fail on a sum that overflows, also where a later value brings it back", src: "select count(distinct g), sum(h) from b where g = 40", err: "1/1: integer overflow"},
		{name: "should fail on an average whose sum overflows in some order of its values", src: "select count(distinct g), avg(h) from b where g = 40", err: "1/1: integer overflow"},
		{name: "should compute the first of two equal results before the one that ORDER BY names", src: "select 6 / count(distinct g / (h - h)) as a, 6 / count(distinct g / (h - h)) as b from a where g is null group by g order by b, g", err: "s4ql: division by zero in / (at offset 7)"},
		{name: "should fail on a real that is not finite", src: "select count(distinct h * 1e308 * 10) from a", err: "s4ql: real result that is not finite in * (at offset 22)"},
		{name: "should divide NULL by zero", src: "select count(distinct g / (h - h)) from a where g is null", rows: "0"},
		{name: "should test a constant of HAVING after the rows without GROUP BY", src: "select count(distinct 6 / h) from a having 1 = 0", err: "s4ql: division by zero in / (at offset 22)"},
		{name: "should read nothing for groups that a constant of HAVING drops", src: "select g, count(distinct h) from a group by g having 1 = 0", direction: "forward", spooled: -1},
		{name: "should sort nothing for groups that a constant of HAVING drops", src: "select g, count(distinct h) from a group by g having 1 = 0 order by count(distinct h), g", direction: "forward"},
		{name: "should drop the one row by HAVING", src: "select count(distinct h) from a having count(distinct g) > 2", rows: "", spooled: 7},
		{name: "should not order the one row", src: "select count(distinct h) from a order by 6 / (count(distinct g) - 2)", rows: "5", spooled: 7},
		{name: "should fail on a row", src: "select count(distinct 6 / h) from a", err: "s4ql: division by zero in / (at offset 22)"},
		{name: "should give the groups before an error", src: "select g, count(distinct 6 / h) from a group by g order by g", rows: "null,2 1,2", err: "s4ql: division by zero in / (at offset 25)"},
		{name: "should count over a left join", src: "select count(distinct b.k), count(distinct a.k), count(*) from a left join b on b.g = a.g", rows: "2,6,8", spooled: 8},
		{name: "should count over the groups of a join", src: "select a.g, count(distinct b.k) from a left join b on b.g = a.g group by a.g order by a.g", rows: "null,0 1,2 7,0", spooled: 10},
		{name: "should count the values of the last of three tables", src: "select count(distinct c.h), count(distinct a.k), count(*) from a left join b on b.k = a.k left join a c on c.k = b.k", rows: "4,6,6", spooled: 10},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := planCountDistinct(t, test.src)
			outcome := func(rows string, spooled int) stmttest.JoinOutcome {
				event := map[string]string{"statement.direction": test.direction, "statement.spool_rows": fmt.Sprint(spooled)}
				if spooled < 0 {
					delete(event, "statement.spool_rows")
				}
				for _, k := range []string{"statement.access", "statement.index", "statement.order"} {
					event[k] = m.Event()[k]
				}
				return stmttest.JoinOutcome{Rows: strings.Fields(rows), Err: test.err, Event: event}
			}
			got, err := m.Judge(outcome(test.rows, test.spooled), nil)
			is.NotError(t, err)
			is.Equal(t, "", got)
			got, err = m.Judge(outcome(test.rows+" 77", test.spooled), nil)
			is.NotError(t, err)
			is.True(t, strings.HasPrefix(got, "count(distinct x) over "), got)
			if test.err == "" {
				got, err = m.Judge(outcome(test.rows, test.spooled+1), nil)
				is.NotError(t, err)
				is.True(t, strings.HasPrefix(got, "the event of the count(distinct x) has statement.spool_rows "), got)
			}
		})
	}
}
