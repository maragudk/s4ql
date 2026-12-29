package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func callTables(name string) (string, []stmttest.TableColumn) {
	switch strings.ToLower(name) {
	case "t":
		return "t", []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "g", Type: "INT"}, {Name: "r", Type: "REAL"}, {Name: "s", Type: "TEXT"}}
	case "w":
		return "w", []stmttest.TableColumn{{Name: "id", Type: "INT", PrimaryKey: true}, {Name: "f", Type: "REAL"}, {Name: "t", Type: "INT"}}
	}
	return "", nil
}

func TestAddingCalls(t *testing.T) {
	for _, tc := range []struct {
		src  string
		args []any
		// want has a word for each call: its name, and those of its fields that are set.
		want []string
		// limits are the texts of the selects.
		limits []string
	}{
		{"select sum(k), sum(r), min(r), total(s order by k) from t", nil, []string{"sum", "sum real open", "total ordered settled"}, []string{"select k from t limit 1", "select r from t limit 1", `select s from t order by "k" limit 1`}},
		{"select avg(r + ? order by g desc, k, -g) from t where k > ?", []any{int64(1), int64(2)}, []string{"avg ordered real settled"}, []string{`select r + ?1 from t where k > ?2 order by "g", "k" limit 1`}},
		{"select sum(g + ?), sum(g + ?), sum(?) from t", []any{1.5, int64(2), 2.5}, []string{"sum real open", "sum", "sum real settled"}, nil},
		{"select sum(r order by r), sum(R order by t.r), sum(r + 1 order by r) from t", nil, []string{"sum ordered real settled signed", "sum ordered real settled signed", "sum ordered real signed"}, nil},
		{"select r, sum(r) from t group by r", nil, []string{"sum real settled signed"}, []string{`select r from t order by "r" limit 1`}},
		{"select g as r, sum(r) from t group by r", nil, []string{"sum real settled signed"}, nil},
		{"select r * 2.0 as d, sum(r * 2.0) from t group by d", nil, []string{"sum real settled"}, []string{"select r * 2.0 from t limit 1"}},
		{"select sum(case when k > 1 then r else g end), sum(case when r > 1.0 then k end), sum(nullif(k, r)), sum(coalesce(k, r)), sum(cast(s as real)), sum(length(s)) from t", nil, []string{"sum real open", "sum", "sum", "sum real open", "sum real open", "sum"}, nil},
		// Rows that tie on every column of the argument add the same, but where a zero has two signs.
		{"select sum(g * 1.0 order by g), sum(k * 0.5 + g order by g), sum(g * 1.5 + r order by g, r), sum(g * 1.5 order by k + 1) from t", nil, []string{"sum ordered real settled", "sum ordered real", "sum ordered real signed", "sum ordered real"}, nil},
		{"select sum(g * 1.0), sum(r * 1.0) from t where g = 1 and r = 1.0", nil, []string{"sum real settled", "sum real"}, nil},
		{"with a as (select r as x, k from t), b as (select x, k from a where k > 1) select sum(x), sum(k) from b", nil, []string{"sum real", "sum"}, []string{"with a as (select r as x, k from t), b as (select x, k from a where k > 1) select x from b limit 1", "with a as (select r as x, k from t), b as (select x, k from a where k > 1) select k from b limit 1"}},
		{"with a(x, y) as (select k, r from t) select sum(y), sum(x) from a", nil, []string{"sum real", "sum"}, nil},
		{"select sum(v) from (select k as v from t union all select r from t)", nil, []string{"sum real"}, []string{"select v from (select k as v from t union all select r from t) limit 1"}},
		{"select sum(v) from (select sum(k) as v from t group by g union all select count(*) from t)", nil, []string{"sum", "sum"}, []string{`select k from t order by "g" limit 1`, "select v from (select sum(k) as v from t group by g union all select count(*) from t) limit 1"}},
		{"select sum(v) from (select avg(k) as v from t group by g)", nil, []string{"avg", "sum real"}, nil},
		{"select sum(t.k), sum(w.f order by t.k, w.id) from t join w on w.t = t.k where t.g = 1", nil, []string{"sum", "sum ordered real"}, []string{"select t.k from t join w on w.t = t.k where t.g = 1 limit 1", `select w.f from t join w on w.t = t.k where t.g = 1 order by "t"."k", "w"."id" limit 1`}},
		{"select g from t group by g having sum(r) > 0.0 order by avg(k order by k)", nil, []string{"sum real", "avg ordered settled"}, nil},
		{"select k from t where k = (select sum(f) from w where w.t = 1)", nil, []string{"sum real"}, []string{"select f from w where w.t = 1 limit 1"}},
		{"select k, sum(k) over () from t", nil, nil, nil},
		// The primary key tells the rows of one table apart, and not those of a join or a body.
		{"select sum(r order by g, k desc), sum(r * 2.0 order by g) from t group by k", nil, []string{"sum ordered real settled", "sum ordered real settled"}, nil},
		{"select sum(r order by k) from (select k, r from t)", nil, []string{"sum ordered real"}, nil},
		{"select sum(t.r order by t.k) from t join w on w.t = t.k", nil, []string{"sum ordered real"}, nil},
		{"select sum(r) from t where g > 1", nil, []string{"sum real"}, nil},
		{"select sum((g + 1) * 0.5 order by g + 1), sum((r + 1) * 0.5 order by r + 1), sum((g + 1) * 0.5 + g order by g + 1), sum((g + ?) * 0.5 order by g + ?) from t", []any{int64(1), int64(2)}, []string{"sum ordered real settled", "sum ordered real", "sum ordered real", "sum ordered real"}, nil},
		{"select sum((w.t + 1) * t.r order by t.k, w.t + 1) from t join w on w.t = t.k", nil, []string{"sum ordered real"}, []string{`select (abs(0) + 0) * t.r from t join w on w.t = t.k order by "t"."k" limit 1`}},
		{"select sum(length(s || 'x') * r order by k, s || 'x') from (select * from t)", nil, []string{"sum ordered real"}, []string{`select length(lower('')) * r from (select * from t) order by "k" limit 1`}},
		{"select sum(n * 0.1 order by n + 1) from (select k + 1 as n from t) where n = 7", nil, []string{"sum ordered real"}, nil},
		{"select sum(n * 0.1) from (select k as n from t) where n = 7", nil, []string{"sum real settled"}, nil},
		// A subquery has one value for every row unless it reads the row.
		{"select sum(x.r) from t as x where x.r = (select y.r from t as y where y.k = x.k)", nil, []string{"sum real"}, nil},
		{"select sum(x.r) from t as x where x.r = (select max(y.r) from t as y)", nil, []string{"sum real settled"}, nil},
		{`select "sum"(r), "AVG"(k order by g) from t`, nil, []string{"sum real open", "avg ordered"}, []string{"select r from t limit 1", `select k from t order by "g" limit 1`}},
		{"delete from t where r = (select total(t) from w)", nil, []string{"total"}, []string{"select t from w limit 1"}},
		{"insert into w select k, sum(r), 1 from t group by k", nil, []string{"sum real settled"}, []string{`select r from t order by "k" limit 1`}},
	} {
		t.Run(tc.src, func(t *testing.T) {
			s, err := stmt.Check(tc.src)
			if err != nil {
				// A sum over a window is refused, and has no call here.
				is.Equal(t, 0, len(tc.want), err.Error())
				return
			}
			var got, limits []string
			for _, c := range stmttest.AddingCalls(tc.src, s, tc.args, callTables) {
				words := c.Aggregate.String()
				for _, field := range []struct {
					set  bool
					name string
				}{{c.Ordered, " ordered"}, {c.Real, " real"}, {c.Settled, " settled"}, {c.Signed, " signed"}, {c.Open, " open"}} {
					if field.set {
						words += field.name
					}
				}
				is.True(t, strings.HasPrefix(strings.ReplaceAll(strings.ToLower(tc.src[c.Offset:]), `"`, ""), c.Aggregate.String()+"("), tc.src)
				got, limits = append(got, words), append(limits, c.Limit)
			}
			is.EqualSlice(t, tc.want, got)
			if tc.limits != nil {
				is.EqualSlice(t, tc.limits, limits)
			}
		})
	}
}

func TestAddingCall_Refusal(t *testing.T) {
	t.Run("should name the form", func(t *testing.T) {
		for want, c := range map[string]stmttest.AddingCall{
			"s4ql: not supported: sum of a REAL without ORDER BY in the call (at offset 7)":                 {Aggregate: stmt.AggSum, Offset: 7},
			"s4ql: not supported: total of a REAL under an ORDER BY in the call that can tie (at offset 0)": {Aggregate: stmt.AggTotal, Ordered: true},
		} {
			is.Equal(t, want, c.Refusal())
			is.True(t, stmttest.RefusesOrder(want))
		}
		is.True(t, !stmttest.RefusesOrder("s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset 7)"))
	})
}

func TestAnyOrder(t *testing.T) {
	t.Run("should have a sum overflow where some order of its rows does", func(t *testing.T) {
		for src, want := range map[string]string{
			"select sum(k) as s, count(*) from t":     "select iif(sum(max(k, 0)) + sum(min(k, 0)) is null, sum(k), sum(k)) as s, count(*) from t",
			"select avg(k + ?) from t where k < ?":    fmt.Sprintf("select iif(sum(max(%[1]v, 0)) + sum(min(%[1]v, 0)) is null, avg(%[1]v), avg(%[1]v)) from t where k < ?2", "k + ?1"),
			"select sum(k order by g), max(k) from t": "select sum(k order by g), max(k) from t",
			"select count(*) from t where k = ?":      "select count(*) from t where k = ?",
			"select sum(k":                            "select sum(k",
		} {
			is.Equal(t, want, stmttest.AnyOrder(src, nil))
		}
		is.Equal(t, "select iif(sum(max(k, 0)) + sum(min(k, 0)) is null, sum(k order by g), sum(k order by g)) from t", stmttest.AnyOrder("select sum(k order by g) from t", map[int]bool{7: true}))
	})
}

func TestReordered(t *testing.T) {
	t.Run("should add the values of rows that tie in an order of their own", func(t *testing.T) {
		const src = "select sum(r), avg(r + ? order by g desc), min(k) from t where k > ?"
		is.Equal(t, "select sum(r order by r), avg(r + ?1 order by g desc, r + ?1), min(k) from t where k > ?2", stmttest.Reordered(src, false))
		is.Equal(t, "select sum(r order by r desc), avg(r + ?1 order by g desc, r + ?1 desc), min(k) from t where k > ?2", stmttest.Reordered(src, true))
	})
}
