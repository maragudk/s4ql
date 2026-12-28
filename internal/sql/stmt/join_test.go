package stmt_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestJoin(t *testing.T) {
	for _, src := range []string{
		"select a.*, b.k from t as a join t b on a.k=b.k and b.x>? where a.x=? order by a.k,b.k limit ?",
		"select a.k+?,count(b.k) from t a inner join u b on b.k=a.k where b.x=? group by a.k having count(b.k)>?",
		"select t.* from t cross join u on t.k=u.k and u.x in (?, ?, ?)",
	} {
		st, err := stmt.Check(src)
		is.NotError(t, err, src)
		is.Equal(t, 3, st.Parameters())
	}
	for op, left := range map[string]bool{
		"join": false, "inner join": false, "cross join": false,
		"left join": true, "left outer join": true, "LEFT OUTER JOIN": true, "outer left join": true,
	} {
		src := "select a.k from a " + op + " b on b.k=a.k and b.x=? where a.x=?"
		st, err := stmt.Check(src)
		is.NotError(t, err, src)
		is.Equal(t, left, st.(*stmt.Select).Joins[0].Left, src)
		is.Equal(t, 2, len(st.(*stmt.Select).Joins[0].On), src)
		is.Equal(t, 1, len(st.(*stmt.Select).Where), src)
	}

	t.Run("should give every join in the order of the text", func(t *testing.T) {
		st, err := stmt.Check("select a.*,?,* from a join b as x on x.k=a.k and x.v=? left join c on c.k=x.k left join a y on y.k=c.k and y.v in (?,?) and a.k>? where c.k=? limit ?")
		is.NotError(t, err)
		s := st.(*stmt.Select)
		is.Equal(t, 3, len(s.Joins))
		for i, want := range []struct {
			left         bool
			table, alias string
			on           int
		}{{false, "b", "x", 2}, {true, "c", "", 1}, {true, "a", "y", 3}} {
			j := s.Joins[i]
			is.Equal(t, want.left, j.Left)
			is.Equal(t, want.table, j.Table.Value)
			is.Equal(t, want.alias, j.Alias.Value)
			is.Equal(t, want.on, len(j.On))
		}
		is.Equal(t, 6, len(s.On()))
		is.EqualSlice(t, []int{9, 13}, s.Stars)
		is.Equal(t, 7, s.Parameters())
		is.Equal(t, 2, s.Joins[0].On[1].Value.Parameter)
		is.Equal(t, 6, s.Where[0].Value.Parameter)
	})

	t.Run("should take eight tables", func(t *testing.T) {
		st, err := stmt.Check(chain(8))
		is.NotError(t, err)
		is.Equal(t, 7, len(st.(*stmt.Select).Joins))
	})
}

// chain is a join of n tables, each with the one before it.
func chain(n int) string {
	src := "select t0.k from t t0"
	for i := range n - 1 {
		src += fmt.Sprintf(" join t t%v on t%[1]v.k=t%[2]v.k", i+1, i)
	}
	return src
}

func TestJoinRefusals(t *testing.T) {
	const oneRow = "join without ON"

	const nestedJoin = "join in parentheses"
	const nestedFirst = "join in parentheses"
	const nestedLeft = "LEFT JOIN of a join in parentheses"

	const rightAfter = "RIGHT join after another join"
	for _, tc := range []struct{ sql, what string }{
		{"select * from (a left join (b join c on b.k=c.k) on a.k=b.k)", nestedLeft},
		{"select * from (a join b on a.k=b.k) left join (c join d on c.k=d.k) on c.k=b.k", nestedLeft},
		{"select * from a join (b left join (c join d on c.k=d.k) on c.k=b.k) on a.k=b.k", nestedLeft},
		{"select * from a where k=(select k from (b))", nestedFirst},
		// The left join in the subquery is none of the FROM around it.
		{"select * from (a) join b on b.k=a.k and exists (select * from c left join (d join e on e.k=d.k) on d.k=c.k)", nestedFirst},
		{"select * from a join (b right join c on c.k=b.k) on b.k=a.k", "RIGHT join"},
		{"select * from (a) right join b on b.k=a.k", "RIGHT join"},
		{"select * from (a join b on b.k=a.k) right join c on c.k=b.k", rightAfter},
		{"select * from a join (b join c on c.k=b.k right join d on d.k=c.k) on b.k=a.k", rightAfter},
		{"select * from a left join (b join c on c.k=b.k right join d on d.k=c.k) on d.k=a.k", nestedLeft},
		{"select * from a left join (b join c on c.k=b.k) on b.k=a.k right join d on d.k=c.k", rightAfter},
		{"select * from a join (b full join c on c.k=b.k) on b.k=a.k", "FULL join"},
		{"select * from a join (b left outer right join c on c.k=b.k) on b.k=a.k", "FULL join"},
		// The table of the innermost subquery is not one of the join.
		{"select * from a where exists (select b.k from b join c on c.k=b.k where b.k=a.k and b.k=(select k from a))", "join in a subquery that names a table outside it"},
		{"select * from a where exists (select b.k from b join c on c.k=b.k where b.k=(select b.k from a as x where x.k=c.k))", "join in a subquery"},
		{"select * from a where k=(select b.k, c.k from b join c on c.k=b.k)", "subquery of more than one column"},
		{"select * from a where k=(select k, g from b join c on c.k=b.k)", "subquery of more than one column"},
		{"create table t (k int primary key, v int default ((select k from b join c on c.k=b.k))) strict, without rowid", "join in DEFAULT"},
		{"select * from a where k=(select b.k from b join c on b.k=c.k)", "join in a subquery"},
		{"select * from a where k=(select B.k from b join c as \"X y\" on b.k=\"x Y\".k)", "join in a subquery"},
		{"select * from a where exists (select b.k from b join c on b.k=c.k where b.g=a.g)", "join in a subquery that names a table outside it"},
		{"select * from a where exists (select * from (b join c on b.k=c.k and c.g=a.g))", "join in a subquery that names a table outside it"},
		{"select * from a where exists (select json_group_array(b.k) from b join c on c.k=b.k where b.g=a.g)", "join in a subquery that names a table outside it"},
		{"select * from a where exists (select (select max(b.k) from d) from b join c on c.k=b.k where b.g=a.g)", "join in a subquery that names a table outside it"},
		{"select * from a where exists (select 1 from b left join c on c.k=a.k)", "join in a subquery that names a table outside it"},
		{"select * from a where exists (select 1 from b join c on c.k=b.k where b.g=a.g and b.k in (select k from d left join e on e.k=d.k))", "join in a subquery that names a table outside it"},
		{"select * from a where k=(select a.k from a as x join c on x.k=c.k)", "join in a subquery that names a table outside it"},
		{"delete from a where exists (select * from b join c on b.k=c.k where b.k=a.k)", "join in DELETE by a subquery that names a table outside it"},
		{"update a set v=1 where k=(select b.k from b join c on b.k=c.k where b.g=a.g)", "join in UPDATE by a subquery that names a table outside it"},
		{"select * from a right join b on a.k=b.k", "RIGHT join"},
		{"select * from a right outer join b on a.k=b.k", "RIGHT join"},
		{"select * from a outer right join b on a.k=b.k", "RIGHT join"},
		{"select * from a full join b on a.k=b.k", "FULL join"},
		{"select * from a full outer join b on a.k=b.k", "FULL join"},
		{"select * from a left right join b on a.k=b.k", "FULL join"},
		{"select * from a right left join b on a.k=b.k", "FULL join"},
		{"select * from a natural left join b", "NATURAL join"},
		{"select * from a left natural join b", "NATURAL join"},
		{"select * from a left join b using(k)", "USING clause"},
		{"select * from a left join b", "join without ON"},
		{chain(9), "join of more than 8 tables"},
		{"select * from a join b on a.k=b.k right join c on b.k=c.k", "RIGHT join after another join"},
		{"select * from a join b on a.k=b.k full join c on b.k=c.k", "FULL join"},
		{"select * from a join b on a.k=b.k natural join c", "NATURAL join"},
		{"select * from a join b on a.k=b.k join c using(k)", "USING clause"},
		{"select * from a join b on a.k=b.k join c", "join without ON"},
		{"select * from a join b join c on b.k=a.k", "join without ON"},
		{"select * from a join b on a.k=b.k, c", "comma join"},
		{"select * from (a join b on a.k=b.k) join c on b.k=c.k", nestedFirst},
		{"select * from (a join b on a.k=b.k) left join c on b.k=c.k", nestedFirst},
		{"select * from a join (b join c on b.k=c.k) on a.k=b.k", nestedJoin},
		{"select * from a join (b left join c on b.k=c.k) on a.k=b.k", nestedJoin},
		{"select * from a left join (b) on a.k=b.k", nestedFirst},
		{"select * from (a) join (b join c on c.k=b.k) on b.k=a.k", nestedJoin},
		{"select * from (a join (b join c on c.k=b.k) on b.k=a.k)", nestedJoin},
		{"select * from a cross join (b join c on c.k=b.k)", nestedFirst},
		{"select * from a join (b join c on c.k=b.k) using (k)", "USING clause"},
		{"select * from a left join (b join c on b.k=c.k) on a.k=b.k", nestedLeft},
		{"select * from a outer left join ((b join c on b.k=c.k)) on a.k=b.k", nestedLeft},
		{"select * from a where k=(select k from (b join c on b.k=c.k))", "join in a subquery"},
		{"select * from a where k=(select k from b left join c on b.k=c.k)", "join in a subquery"},
		{"select * from a natural join b", "NATURAL join"},
		{"select * from a outer join b on a.k=b.k", "join operator"},
		{"select * from a left inner join b on a.k=b.k", "combination of join operators"},
		{"select * from a left cross join b on a.k=b.k", "combination of join operators"},
		{"select * from a right inner join b on a.k=b.k", "combination of join operators"},
		{"select * from a full cross join b on a.k=b.k", "combination of join operators"},
		{"select * from a outer inner join b on a.k=b.k", "combination of join operators"},
		{"select * from a outer outer join b on a.k=b.k", "join operator"},
		{"select * from a join b using(k)", "USING clause"},
		{"select * from a,b", "comma join"},
		{"select * from a join b", "join without ON"},
		{"select * from a cross join b", "join without ON"},
		{"select * from a join (select max(k) as m from b) as c", oneRow},
		{"select * from a cross join (select max(k) as m from b)", oneRow},
		{"with c as (select max(k) as m from b) select * from a join c", oneRow},
		{"select * from (select max(k) as m from b) as c join a", "join without ON"},
		{"select * from a, (select max(k) as m from b) as c", "comma join"},
		{"select * from a right join (select * from b) as c on c.k=a.k", "RIGHT join"},
		{"select * from a join (select * from b) as c using (k)", "USING clause"},
		{"select * from a natural join (select * from b) as c", "NATURAL join"},
		{"select * from a join (select * from b order by k) as c on c.k=a.k", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select * from a where k in (select a.k from a join (select * from b) as c on c.k=a.k)", "subquery in FROM of a subquery"},
		{"select * from a where k=(select k from b join c on b.k=c.k)", "join in a subquery"},
		{"update a set v=1 from b join c on b.k=c.k", "join in UPDATE"},
		{"delete from a where exists (select * from b join c on b.k=c.k)", "join in DELETE"},
		{"update a set v=1 where k=(select k from b join c on b.k=c.k)", "join in UPDATE"},
	} {
		_, err := stmt.Check(tc.sql)
		var refused *stmt.NotSupportedError
		is.True(t, errors.As(err, &refused), tc.sql)
		is.Equal(t, tc.what, refused.What, tc.sql)
		checkNotSupported(t, tc.sql, err, refused)
	}
	_, err := stmt.Check("delete from a join b on a.k=b.k")
	is.Equal(t, `near "join": syntax error`, err.Error())
}

func TestJoinDepth(t *testing.T) {
	q := "select * from a join b on a.k=b.k where a.k=1" + strings.Repeat(" and a.k=1", 996)
	_, err := stmt.Check(q)
	is.NotError(t, err)
	_, err = stmt.Check(q + " and a.k=1")
	is.Error(t, stmt.ErrNotSupported, err)
}

func TestSelect_Tables(t *testing.T) {
	for _, test := range []struct {
		name, src string
		tables    []string
	}{
		{"should give none of a select without a table", "select 1", nil},
		{"should give those of a join, each place in the text once", "select a.k from t as a join u on u.k = a.k join t as b on b.k = u.k", []string{"t", "u", "t"}},
		{"should give those of a body in a body, and of each arm of a compound", "select k from (select k from (select k from t) union all select k from u) union select k from V", []string{"t", "u", "V"}},
		{"should give those of a common table expression that is read twice once", "with x as (select k from t) select k from x union all select k from x", []string{"t"}},
		{"should give those of the subqueries", "select k, (select max(k) from u) as v from t where k in (select k from v) and exists (select 1 from w where w.k = t.k)", []string{"t", "u", "v", "w"}},
		{"should give those of a subquery in a body", "select k from (select k from t where k in (select k from u))", []string{"t", "u"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			var got []string
			for _, n := range s.(*stmt.Select).Tables() {
				is.True(t, strings.HasPrefix(test.src[n.Offset:], n.Value))
				got = append(got, n.Value)
			}
			is.EqualSlice(t, test.tables, got)
		})
	}
}
