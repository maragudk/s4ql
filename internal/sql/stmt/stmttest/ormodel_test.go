package stmttest_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestJoinModel_Judge_groups(t *testing.T) {
	// The groups of a are NULL, 1, and 7, and a row of the last has 0 in h.
	const (
		having = "select g, count(*) from a group by g having count(*) > 9 or 6 / max(h) > 0 order by g"
		where  = "select g, count(*) from a where h > 9 or 6 / h > 0 group by g order by g"
		sum    = "select g + 0, count(*) from a where h > 9 or 6 / h > 0 group by g + 0 order by g + 0"
		guard  = "select g, count(*) from a where k <> 3 and (h > 9 or 6 / ((k - 3) * h) <> 0) group by g order by g"
		key    = "select 5 / h, count(*) from a where k = 1 or k = 2 group by 5 / h"
		keyed  = "select h + 0, count(*) from a group by h + 0 having h + 0 = 1 or 6 / (h + 0) > 0 order by h + 0 desc"
		byAgg  = "select g, count(*) from a group by g having count(*) > 9 or 6 / max(h) > 0 order by count(*), g"
	)
	for _, test := range []struct {
		name, src string
		rows      []string
		first, ok bool
	}{
		{"should take every group before the one that fails", having, []string{"null,1", "1,2"}, false, true},
		{"should report a group that is missing before the error", having, []string{"1,2"}, false, false},
		{"should report the last group that is missing before the error", having, []string{"null,1"}, false, false},
		{"should report an error without the groups before it", having, nil, false, false},
		{"should take the first group", having, []string{"null,1"}, true, true},
		{"should report another group as the first", having, []string{"1,2"}, true, false},
		{"should take every group before a row that fails", where, []string{"null,1", "1,2"}, false, true},
		{"should report the last group that is missing before a row that fails", where, []string{"null,1"}, false, false},
		{"should report a row that fails without the groups before it", where, nil, false, false},
		{"should take no group before a row that fails, where the rows are sorted by a computed term", sum, nil, false, true},
		{"should report a group before a row that fails, where the rows are sorted by a computed term", sum, []string{"null,1", "1,2"}, false, false},
		{"should take no group before one that fails, where an aggregate orders them", byAgg, nil, false, true},
		{"should take no error of a row that an earlier condition leaves out", guard, []string{"1,2"}, false, true},
		{"should take no group before a key that fails", key, nil, false, true},
		{"should report a group before a key that fails", key, []string{"6,2"}, false, false},
		{"should take no group before a condition on a computed key that fails", keyed, nil, false, true},
		{"should report a group before one that fails, where an aggregate orders them", byAgg, []string{"null,1"}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := stmttest.JoinOutcome{Rows: test.rows, First: test.first}
			if !test.first {
				got.Err = fmt.Sprintf("%v in / (at offset %v)", stmttest.JoinDivision, strings.LastIndex(test.src, " / ")-1)
			}
			failure, err := planJoin(t, test.src, nil, joinQuery(t)).Judge(got, nil)
			is.NotError(t, err)
			is.Equal(t, test.ok, failure == "", failure)
		})
	}
}

func TestJoinModel_Judge_groupErrors(t *testing.T) {
	// fails is the operand of the division that fails, or "", with the rows before it.
	for _, test := range []struct {
		name, src, fails string
		rows             []string
	}{
		{"should compute no key of a row that WHERE leaves out", "select 6 / h, count(*) from a where k = 1 or k = 3 group by 6 / h having 6 / (max(k) - 1) > 0", "6 / (max", []string{"3,1"}},
		{"should compute the keys in the order of GROUP BY", "select count(*) from a where k = 2 or k = 4 group by 6 / h, 7 / h order by 7 / h, 6 / h", "6 / h, 7", nil},
		{"should read the groups that an aggregate orders in the order of their keys", "select k + 0, count(*) from a group by k + 0 having 6 / (max(k) - 1) > 9 or 7 / (max(k) - 4) > 9 order by count(*), k + 0 desc", "7 / (max", nil},
		{"should give every group where a condition on the key leaves out the one that fails", "select g, max(5 / h) from a where k > 0 or h = 7 group by g having g = 1 or 1 = 2 order by g", "", []string{"1,5"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := stmttest.JoinOutcome{Rows: test.rows}
			if test.fails != "" {
				got.Err = fmt.Sprintf("%v in / (at offset %v)", stmttest.JoinDivision, strings.Index(test.src, test.fails))
			}
			failure, err := planJoin(t, test.src, nil, joinQuery(t)).Judge(got, nil)
			is.NotError(t, err)
			is.Equal(t, "", failure)
		})
	}
}

func TestOrWrite_Judge(t *testing.T) {
	// In the order of the key, the first row of a overflows in the condition, or divides by zero in SET, and
	// the last divides by zero in the condition.
	const (
		where = " where h + 9223372036854775807 < 0 or 6 / (k - 4) > 9"
		set   = "update a set h = 6 / (k - 1) where k = 1 or 6 / (k - 4) < 9"
	)
	fails := func(src, kind, operand string) string {
		return fmt.Sprintf("%v (at offset %v)", kind, strings.Index(src, operand))
	}
	const overflow, division = "s4ql: integer overflow in +", stmttest.JoinDivision + " in /"
	for _, test := range []struct {
		name, src, err string
		ok             bool
	}{
		{"should take the error of the first row that fails", "update a set g = 1" + where, fails("update a set g = 1"+where, overflow, "h +"), true},
		{"should report the error of a later row", "update a set g = 1" + where, fails("update a set g = 1"+where, division, "6 / (k - 4)"), false},
		{"should report a write that succeeds where a row fails", "delete from a" + where, "", false},
		{"should take the error of the first row of a delete with RETURNING", "delete from a" + where + " returning k", fails("delete from a"+where, overflow, "h +"), true},
		{"should take the error of SET before that of the condition of a later row", set, fails(set, division, "6 / (k - 1)"), true},
		{"should report the error of the condition of a later row than one whose SET fails", set, fails(set, division, "6 / (k - 4)"), false},
		{"should take the error of the condition first where RETURNING needs the rows first", set + " returning k", fails(set, division, "6 / (k - 4)"), true},
		{"should report the error of SET where RETURNING needs the rows first", set + " returning k", fails(set, division, "6 / (k - 1)"), false},
		{"should take the error of SET where the condition fails for no row", set[:strings.Index(set, "6 / (k - 4)")] + "k = 2 returning k", fails(set, division, "6 / (k - 1)"), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			table := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}}}
			w, err := stmttest.PlanOrWrite(test.src, s, nil, table, nil, joinQuery(t, "update a set h = 0 where k = 4"))
			is.NotError(t, err)
			failure := w.Judge(test.err, "", nil)
			is.Equal(t, test.ok, failure == "", failure)
		})
	}
}

func TestPlanOrWrite(t *testing.T) {
	table := stmttest.JoinTable{
		Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT", Nullable: true}, {Name: "h", Type: "INT"}},
		Indexes: []stmttest.TableIndex{{Name: "a_g", Columns: []stmttest.IndexKeyColumn{{Position: 1}}}},
	}
	plan := func(t *testing.T, src string, forced *stmttest.Access, setup ...string) (*stmttest.OrWrite, error) {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		return stmttest.PlanOrWrite(src, s, nil, table, forced, joinQuery(t, setup...))
	}

	t.Run("should collect the rows first for an update of the index of the rules, also where another access is forced", func(t *testing.T) {
		const src = "update a set g = 6 / (h - 1) where g = 1 and (k = 1 or 6 / (k - 4) < 9)"
		for _, forced := range []*stmttest.Access{nil, {Full: true}} {
			w, err := plan(t, src, forced)
			is.NotError(t, err)
			is.Equal(t, fmt.Sprintf("%v in / (at offset %v)", stmttest.JoinDivision, strings.LastIndex(src, "6 /")), w.Err)
		}
	})

	t.Run("should take the error of the first row in the order of the index of the rules, also where another access is forced", func(t *testing.T) {
		// The rows of a are 1, 4, and 2 in the order of the index, and 3 has no g.
		for _, test := range []struct{ src, fails string }{
			{"update a set h = 6 / (k - 2) + 7 / (k - 4) where g >= 1 and (k = 2 or k = 4)", "7 /"},
			{"update a set h = 1 where g >= 1 and (6 / (k - 2) > 9 or 7 / (k - 4) > 9)", "7 /"},
		} {
			for _, forced := range []*stmttest.Access{nil, {Full: true}} {
				w, err := plan(t, test.src, forced)
				is.NotError(t, err)
				is.Equal(t, fmt.Sprintf("%v in / (at offset %v)", stmttest.JoinDivision, strings.Index(test.src, test.fails)), w.Err)
			}
		}
	})

	t.Run("should take the error of an OR between values of an update of an empty table, also where another access is forced", func(t *testing.T) {
		const src = "update a set h = 1 where g >= 1 and (1 = 2 or 1 + 9223372036854775807 = 1)"
		for _, forced := range []*stmttest.Access{nil, {Full: true}} {
			w, err := plan(t, src, forced, "delete from a")
			is.NotError(t, err)
			is.Equal(t, fmt.Sprintf("s4ql: integer overflow in + (at offset %v)", strings.Index(src, "1 +")), w.Err)
		}
	})

	t.Run("should give the parameters before WHERE, and take no question mark in quotes or in a comment for one", func(t *testing.T) {
		const src = `update a set g = "?" + ? /* ? */, h = case when '?' = 'a' then h else g end where k = ? or k = 2`
		s, err := stmt.Check(src)
		is.NotError(t, err)
		quoted := stmttest.JoinTable{Columns: append(slices.Clone(table.Columns), stmttest.TableColumn{Name: "?", Type: "INT"})}
		w, err := stmttest.PlanOrWrite(src, s, []any{int64(7), int64(1)}, quoted, nil, joinQuery(t, `alter table a add column "?" int`))
		is.NotError(t, err)
		is.EqualSlice(t, []any{int64(7)}, w.Args)
	})

	t.Run("should not hold a value of SET without a column", func(t *testing.T) {
		_, err := plan(t, "update a set g = 6 / 5 where k = 98 or k = 99", nil)
		is.True(t, err != nil)
	})
}

func TestJoinModel_Outcome_betweenValues(t *testing.T) {
	const on = "select a.k, b.k from a left join b on b.g = a.g and "
	const sub = "(1 = 2 or (select k from b) = 1)"
	for _, test := range []struct {
		name, src string
		fails     bool
	}{
		{"should compute an OR in ON of a left join before a later condition that is false", on + sub + " and 1 = 0", true},
		{"should not compute an OR in ON of a left join after a condition that is false", on + "1 = 0 and " + sub, false},
		{"should not compute an OR in ON of a left join after a subquery that is false", on + "(select max(k) from b) = 0 and " + sub, false},
		{"should not compute an OR in ON of a left join after an EXISTS that finds nothing", on + "exists (select * from b where k = 99) and " + sub, false},
		{"should not compute an OR with a subquery in WHERE before a later condition that is false", "select k from a where " + sub + " and 1 = 0", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := planJoin(t, test.src, nil, joinQuery(t)).Outcome(nil)
			is.NotError(t, err)
			is.Equal(t, test.fails, got.Err != "", got.Err)
		})
	}
}
