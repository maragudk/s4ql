package stmt_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSelect_Merge_carried(t *testing.T) {
	// Each value that the merged select carries is written with the number of its result column, or 0.
	names := []string{"k", "g", "a", "b"}
	const body = " from (select k, g, k + 1 as a, g + 2 as b from t) as x"
	const twice = " from (select k, k as g, k + 1 as a, k + 1 as b from t) as x"
	for _, tc := range []struct{ sql, want string }{
		{"select a, coalesce(k, b)" + body, ""},
		{"select k, g, count(*) over ()" + body, ""},
		{"select k, a, count(*) over ()" + body, `2 "k" + 1`},
		{"select coalesce(k, b, a), a, count(*) over ()" + body, `0 "g" + 2, 0 "k" + 1`},
		{"select k, row_number() over (order by a, k)" + body, ""},
		{"select k, count(*) over (), row_number() over (order by a, k)" + body, ""},
		{"select k, row_number() over (order by a, k), count(*) over ()" + body, `0 "k" + 1`},
		{"select k, row_number() over (order by a, k), row_number() over (order by a, k)" + body, ""},
		{"select k, row_number() over (order by a, k) as n" + body + " order by n", `0 "k" + 1`},
		{"select k, row_number() over (order by b, k), row_number() over (order by a, k) as n" + body + " order by n", `0 "g" + 2`},
		{"select k, count(*) over ()" + body + " order by b, k", `3 "g" + 2`},
		{"select coalesce(g, a), max(b), count(*) over ()" + body + " group by 1", `0 "k" + 1`},
		{"select k, a, count(*) over ()" + twice, `2 "k" + 1`},
		{"select k, a, coalesce(k, b), count(*) over ()" + twice, `2 "k" + 1, 0 "k" + 1 length`},
		{"select coalesce(k, g), count(*) over ()" + twice + " order by b, a, k", `0 "k" length, 3 "k" + 1, 3 "k" + 1 length`},
		{"select k, g, g, 'q', count(*) over () from (select k, 7 as g, g as a, g as b from t) as x", `2 7 length`},
		{"select a, count(*) over ()" + body + " group by a", ""},
		{"select g, count(*) over ()" + body + " group by g, coalesce(k, b)", ""},
		{"select g, count(*) over ()" + body + " group by g, coalesce(k, b) order by g, coalesce(k, b)", `0 "g" + 2`},
	} {
		s, err := stmt.Check(tc.sql)
		is.NotError(t, err, tc.sql)
		sel := *s.(*stmt.Select)
		inner := *sel.Body.Select
		for _, s := range []*stmt.Select{&sel, &inner} {
			s.Results = slices.Clone(s.Results)
			for i := range s.Results {
				s.Results[i].Alias = stmt.Name{}
			}
		}
		merged, _ := sel.Merge(&inner, names)
		var got []string
		for _, c := range merged.Carried {
			text := canonical(&stmt.Select{Table: stmt.Name{Raw: "t", Value: "t"}, Results: []stmt.ResultColumn{{Value: stmt.Term{Expression: c.Expression}}}})
			text = strings.TrimSuffix(strings.TrimPrefix(text, "select "), ` from "t"`)
			if text = fmt.Sprint(c.Result, " ", text); c.LengthOnly {
				text += " length"
			}
			got = append(got, text)
		}
		is.Equal(t, tc.want, strings.Join(got, ", "), tc.sql)
	}
}

func TestSelect_Merge(t *testing.T) {
	// listed gives the select with its whole list in Results, without the names of the result columns.
	listed := func(s stmt.Select) *stmt.Select {
		s.Results = slices.Clone(s.Results)
		for _, n := range s.Columns {
			s.Results = append(s.Results, stmt.ResultColumn{Column: n})
		}
		s.Columns = nil
		for i := range s.Results {
			s.Results[i].Alias = stmt.Name{}
		}
		return &s
	}
	parsed := func(t *testing.T, sql string) *stmt.Select {
		t.Helper()
		s, err := stmt.Check(sql)
		is.NotError(t, err, sql)
		return s.(*stmt.Select)
	}
	for _, tc := range []struct {
		name, sql string
		// names of the result columns of the body.
		names []string
		// want is the select that is written by hand, or, with a double quote, the canonical text where no
		// statement of s4ql gives it.
		want   string
		hidden int
	}{
		{"should take the table and the columns of the body", "select v, k from (select k, v from t)", []string{"k", "v"}, "select v, k from t", 0},
		{"should name a column by its position", "with x(b, a) as (select a, b from t) select a, b from x", []string{"b", "a"}, "select b, a from t", 0},
		{"should put the values of the body into each operand of LIKE", "select k from (select k, v || 'a' as w, e from t) where w not like e || '%' escape e", []string{"k", "w", "e"}, "select k from t where v || 'a' not like e || '%' escape e", 0},
		{"should put the conditions of the body first", "select k from (select k, v from t where v > 1) where k < 2 and v = 3", []string{"k", "v"}, "select k from t where v > 1 and k < 2 and v = 3", 0},
		{"should put an expression in place of its name", "select w * 2 from (select k + 1 as w from t) where w > 3", []string{"w"}, "select (k + 1) * 2 from t where k + 1 > 3", 0},
		{"should keep the side of a value that comes first", "select k from (select k, k + 1 as w from t) where 3 < w and 4 < k", []string{"k", "w"}, "select k from t where 3 < k + 1 and 4 < k", 0},
		{"should compare two columns", "select k from (select k, v as w from t) where w = k", []string{"k", "w"}, "select k from t where v = k", 0},
		{"should compare a column with the expression that is one now", "select k from (select k, k + 1 as w from t) where k = w", []string{"k", "w"}, "select k from t where k = k + 1", 0},
		{"should compare a test of an expression for NULL with 1", "select k from (select k, k + 1 as w from t) where w is null", []string{"k", "w"}, `select "k" from "t" where "k" + 1 IS NULL = 1`, 0},
		{"should put the value of the body in a list", "select k from (select k, k + 1 as w from t) where w in (1, k, w)", []string{"k", "w"}, "select k from t where k + 1 in (1, k, k + 1)", 0},
		{"should move the ON of an inner join after the WHERE of the body", "select k from (select t.k, u.v from t join u on u.k = t.k where t.v = 1) where v = 2", []string{"k", "v"}, `select "t"."k" from "t" join "u" on  where "t"."v" = 1 and "u"."k" = "t"."k" and "u"."v" = 2`, 0},
		{"should leave the ON of a left join", "select k from (select t.k, u.v from t left join u on u.k = t.k where t.v = 1) where v = 2", []string{"k", "v"}, "select t.k from t left join u on u.k = t.k where t.v = 1 and u.v = 2", 0},
		{"should group by the values of the body", "select w, count(*) from (select k + 1 as w from t) group by w having w > 1", []string{"w"}, "select k + 1, count(*) from t group by k + 1 having k + 1 > 1", 0},
		{"should group once by two names of one value", "select w, z, count(*) from (select v as w, v as z from t) group by w, z", []string{"w", "z"}, "select v, v, count(*) from t group by v", 0},
		{"should order by an expression that the select shows", "select w from (select k + 1 as w from t) order by w", []string{"w"}, `select "k" + 1 from "t" order by "result 1"`, 0},
		{"should order by an expression that the select does not show, in a result column of its own", "select k from (select k, k + 1 as w from t) order by w desc", []string{"k", "w"}, `select "k", "k" + 1 from "t" order by "result 2" desc`, 1},
		{"should order once by two names of one value", "select w from (select v as w, v as z from t) order by z, w desc", []string{"w", "z"}, "select v from t order by v", 0},
		{"should order by each of two random values", "select hex(randomblob(1)) as a, hex(randomblob(1)) as b from (select k from t) order by a, b", []string{"k"},
			`select hex(randomblob(1)), hex(randomblob(1)) from "t" order by "result 1", "result 2"`, 0},
		{"should number the subqueries of the body before those of the conditions of the select", "select k from (select k from t where k > (select min(k) from u)) where k < (select max(k) from u) and exists (select 1 from u)", []string{"k"},
			"select k from t where k > (select min(k) from u) and k < (select max(k) from u) and exists (select 1 from u)", 0},
		{"should keep an OR of the body one condition beside that of the select", "select k from (select k, v from t where v = 1 or v = 2) where k = 3 and v < 9", []string{"k", "v"},
			"select k from t where (v = 1 or v = 2) and k = 3 and v < 9", 0},
		{"should keep an OR of the select one condition beside that of the body", "select k from (select k, v + 1 as w from t where v = 1) where k = 3 or w = 4 and k > w", []string{"k", "w"},
			"select k from t where v = 1 and (k = 3 or v + 1 = 4 and k > v + 1)", 0},
		{"should number the subqueries in an OR of the body before those in an OR of the select", "select k from (select k from t where k = 1 or k > (select min(k) from u)) where exists (select 2 from u) or k < (select max(k) from u)", []string{"k"},
			"select k from t where (k = 1 or k > (select min(k) from u)) and (exists (select 2 from u) or k < (select max(k) from u))", 0},
		{"should leave an OR in the ON of a left join", "select k from (select t.k, u.v from t left join u on u.k = t.k and (u.v = 1 or t.v = 2)) where v = 2 or k = 1", []string{"k", "v"},
			"select t.k from t left join u on u.k = t.k and (u.v = 1 or t.v = 2) where (u.v = 2 or t.k = 1)", 0},
		{"should put the ON of each inner join of the body after its WHERE and before the conditions of the select, and leave that of a left join", "select k from (select t.k, w.v from t join u on u.k = t.k left join w on w.k = u.k and w.v > 1 join z on z.k = t.v where t.v = 2) where v = 3", []string{"k", "v"},
			`select "t"."k" from "t" join "u" on  left join "w" on "w"."k" = "u"."k" and "w"."v" > 1 join "z" on  where "t"."v" = 2 and "u"."k" = "t"."k" and "z"."k" = "t"."v" and "w"."v" = 3`, 0},
		{"should put a value of the body in a CASE", "select case when w = 1 then w else 0 end from (select k + 1 as w from t)", []string{"w"}, "select case when k + 1 = 1 then k + 1 else 0 end from t", 0},
		{"should give each use of an EXISTS a subquery of its own, and an EXISTS that nothing names none", "select e, e from (select exists (select 1 from u) as e, exists (select 2 from u) as f from t)", []string{"e", "f"},
			"select exists (select 1 from u), exists (select 1 from u) from t", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := parsed(t, tc.sql)
			body := listed(*s.Body.Select)
			got, hidden := listed(*s).Merge(body, tc.names)
			is.Equal(t, tc.hidden, hidden)
			is.True(t, got.Body == nil)
			for i, c := range got.OrderBy {
				if c.Result > 0 {
					name := fmt.Sprint("result ", c.Result)
					got.OrderBy[i].Name = stmt.Name{Value: name, Raw: name}
				}
			}
			want := tc.want
			if !strings.Contains(want, `"`) {
				want = canonical(listed(*parsed(t, want)))
			}
			is.Equal(t, want, canonical(got))
		})
	}

	t.Run("should number the subqueries of a join in the order of the text, ON before WHERE, also when it is merged twice", func(t *testing.T) {
		for _, join := range []string{"join", "left join"} {
			s := parsed(t, "select k from (select t.k from t "+join+" u on u.k = t.k and u.v = (select max(k) from a) where t.v = (select max(k) from b)) where k = (select max(k) from c)")
			once, _ := listed(*s).Merge(listed(*s.Body.Select), []string{"k"})
			s = parsed(t, "select k from (select k from t) where k = (select max(k) from d)")
			twice, _ := listed(*s).Merge(once, []string{"k"})
			var tables string
			for _, q := range twice.Subqueries {
				tables += q.Table.Value
			}
			is.Equal(t, "abcd", tables, join)
			compared := map[string]string{}
			for _, c := range slices.Concat(twice.Where, twice.On()) {
				if k := c.Value.Subquery; k > 0 {
					compared[twice.Subqueries[k-1].Table.Value] = c.Column.Qualifier + "." + c.Column.Value
				}
			}
			is.Equal(t, "map[a:u.v b:t.v c:t.k d:t.k]", fmt.Sprint(compared), join)
		}
	})
}

func TestSelect_WithArguments(t *testing.T) {
	// The columns of u become parameters.
	for _, tc := range []struct {
		name, sql, want string
	}{
		{"should put a parameter in place of a value", "select k from p where p.owner = u.id and x > u.n", "select k from p where p.owner = ? and x > ?"},
		{"should test the column that is left where the text has it on the right", "select k from p where u.id = p.owner and u.n < x", "select k from p where ? = p.owner and ? < x"},
		{"should test the expression that is left", "select k from p where u.id + 1 = x and x * u.n > u.id", "select k from p where ? + 1 = x and x * ? > ?"},
		{"should test the expression that has a column where the other side loses its own", "select k from p where lower(u.s) = lower(p.s) and u.id = p.x + 1", "select k from p where lower(?) = lower(p.s) and ? = p.x + 1"},
		{"should test a value where no side keeps a column", "select k from p where u.id = 1 and 2 < u.n and u.id = u.n and u.id + 1 > 3 and p.k = 1", "select k from p where ? = 1 and 2 < ? and ? = ? and ? + 1 > 3 and p.k = 1"},
		{"should test a parameter for NULL", "select k from p where u.id is null and u.n is not null and p.x is null", "select k from p where ? is null and ? is not null and p.x is null"},
		{"should test a parameter by IN, and put one in the list", "select k from p where u.id in (1, 2) and p.x not in (u.n, u.id + 1, 3)", "select k from p where ? in (1, 2) and p.x not in (?, ? + 1, 3)"},
		{"should test a parameter by LIKE, and put one in the pattern and the escape character", "select k from p where u.s like 'a%' and p.s not like u.s || '%' escape u.e", "select k from p where ? like 'a%' and p.s not like ? || '%' escape ?"},
		{"should go into the sides of an OR", "select k from p where (p.x = u.n or u.id = 3 and p.k = u.id) and p.k > 1", "select k from p where (p.x = ? or ? = 3 and p.k = ?) and p.k > 1"},
		{"should go into the ON of a join", "select p.k from p join q on q.k = p.x and q.v = u.n left join r on r.k = u.id where q.x = u.id", "select p.k from p join q on q.k = p.x and q.v = ? left join r on r.k = ? where q.x = ?"},
		{"should go into aggregates and the HAVING", "select sum(p.x + u.n) from p group by p.x having count(*) > u.n and max(p.x) + u.id > 1", "select sum(p.x + ?) from p group by p.x having count(*) > ? and max(p.x) + ? > 1"},
		{"should go into an expression of the GROUP BY", "select max(p.x) from p group by p.x + u.n", "select max(p.x) from p group by p.x + ?"},
		{"should go into the ORDER BY of groups", "select max(p.x) from p group by p.x order by max(p.x) * u.n, p.x limit 1", "select max(p.x) from p group by p.x order by max(p.x) * ?, p.x limit 1"},
		{"should put a parameter in place of a result column", "select u.n from p", "select ? from p"},
		{"should put a parameter in place of one of several result columns", "select u.n, p.k, u.id + 1, * from p", "select ?, p.k, ? + 1, * from p"},
		{"should put a parameter in place of a value that CASE chooses", "select case when p.x = u.n then u.id else p.k end from p", "select case when p.x = ? then ? else p.k end from p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed := func(sql string) *stmt.Select {
				grouped := strings.Contains(sql, "group by")
				if grouped {
					// Only a subquery has a column of another table beside its groups.
					sql = "select (" + sql + ") from u"
				}
				s, err := stmt.Check(sql)
				is.NotError(t, err, sql)
				if grouped {
					return &s.(*stmt.Select).Subqueries[0]
				}
				return s.(*stmt.Select)
			}
			s, want := parsed(tc.sql), parsed(tc.want)
			before := canonical(s)
			n := 0
			got := s.WithArguments(func(name stmt.Name) int {
				if name.Qualifier != "u" {
					return 0
				}
				n++
				return n
			})
			is.Equal(t, canonical(want), canonical(got))
			is.Equal(t, before, canonical(s), "the select itself stays")
		})
	}

	t.Run("should give a parameter the number of its column each time", func(t *testing.T) {
		s, err := stmt.Check("select k from p where p.x = u.n and p.k = u.id and p.owner = u.n")
		is.NotError(t, err)
		got := s.(*stmt.Select).WithArguments(func(name stmt.Name) int { return map[string]int{"n": 7, "id": 8}[name.Value] })
		is.EqualSlice(t, []int{7, 8, 7}, []int{got.Where[0].Value.Parameter, got.Where[1].Value.Parameter, got.Where[2].Value.Parameter})
	})
}
