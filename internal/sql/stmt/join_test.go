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
	const alone = "; run the subquery first as a SELECT of its own, and write a parameter for its value, or ? = 1 for EXISTS"
	const nestedJoin = "join in parentheses; write the tables one after another without them, and the ON that follows them after their first table"
	const nestedLeft = "LEFT JOIN of a join in parentheses; read the tables in parentheses in a second SELECT by the keys that this one gives"
	const outside = "join in a subquery that names a table outside it; join the tables of the subquery in the outer SELECT, with GROUP BY for one row of each key"
	const keys = " by a subquery that names a table outside it; read the keys of the rows first by a SELECT that joins the tables, and write them as parameters"
	for _, tc := range []struct{ sql, what string }{
		{"select * from (a left join (b join c on b.k=c.k) on a.k=b.k)", nestedLeft},
		{"select * from (a join b on a.k=b.k) left join (c join d on c.k=d.k) on c.k=b.k", nestedLeft},
		{"select * from a join (b left join (c join d on c.k=d.k) on c.k=b.k) on a.k=b.k", nestedLeft},
		{"select * from a where k=(select k from (b))", nestedJoin},
		{"select * from a where k=(select b.k from b join c on b.k=c.k)", "join in a subquery" + alone},
		{"select * from a where k=(select B.k from b join c as \"X y\" on b.k=\"x Y\".k)", "join in a subquery" + alone},
		{"select * from a where exists (select b.k from b join c on b.k=c.k where b.g=a.g)", outside},
		{"select * from a where exists (select * from (b join c on b.k=c.k and c.g=a.g))", outside},
		{"select * from a where k=(select a.k from a as x join c on x.k=c.k)", outside},
		{"delete from a where exists (select * from b join c on b.k=c.k where b.k=a.k)", "join in DELETE" + keys},
		{"update a set v=1 where k=(select b.k from b join c on b.k=c.k where b.g=a.g)", "join in UPDATE" + keys},
		{"select * from a right join b on a.k=b.k", "RIGHT join; swap the tables and write LEFT JOIN"},
		{"select * from a right outer join b on a.k=b.k", "RIGHT join; swap the tables and write LEFT JOIN"},
		{"select * from a outer right join b on a.k=b.k", "RIGHT join; swap the tables and write LEFT JOIN"},
		{"select * from a full join b on a.k=b.k", "FULL join"},
		{"select * from a full outer join b on a.k=b.k", "FULL join"},
		{"select * from a left right join b on a.k=b.k", "FULL join"},
		{"select * from a right left join b on a.k=b.k", "FULL join"},
		{"select * from a natural left join b", "NATURAL join"},
		{"select * from a left natural join b", "NATURAL join"},
		{"select * from a left join b using(k)", "USING clause"},
		{"select * from a left join b", "join without ON"},
		{chain(9), "join of more than 8 tables; join the first 8, and read the others in a second SELECT by the keys that this one gives"},
		{"select * from a join b on a.k=b.k right join c on b.k=c.k", "RIGHT join after another join; read its table in a SELECT of its own, and the others in a second SELECT by the keys that this one gives"},
		{"select * from a join b on a.k=b.k full join c on b.k=c.k", "FULL join"},
		{"select * from a join b on a.k=b.k natural join c", "NATURAL join"},
		{"select * from a join b on a.k=b.k join c using(k)", "USING clause"},
		{"select * from a join b on a.k=b.k join c", "join without ON"},
		{"select * from a join b join c on b.k=a.k", "join without ON"},
		{"select * from a join b on a.k=b.k, c", "comma join"},
		{"select * from (a join b on a.k=b.k) join c on b.k=c.k", nestedJoin},
		{"select * from (a join b on a.k=b.k) left join c on b.k=c.k", nestedJoin},
		{"select * from a join (b join c on b.k=c.k) on a.k=b.k", nestedJoin},
		{"select * from a join (b left join c on b.k=c.k) on a.k=b.k", nestedJoin},
		{"select * from a left join (b) on a.k=b.k", nestedJoin},
		{"select * from a left join (b join c on b.k=c.k) on a.k=b.k", nestedLeft},
		{"select * from a outer left join ((b join c on b.k=c.k)) on a.k=b.k", nestedLeft},
		{"select * from a where k=(select k from (b join c on b.k=c.k))", "join in a subquery" + alone},
		{"select * from a where k=(select k from b left join c on b.k=c.k)", "join in a subquery" + alone},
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
		{"select * from a join (select * from b) as c on c.k=a.k", "subquery in FROM"},
		{"select * from a where k=(select k from b join c on b.k=c.k)", "join in a subquery" + alone},
		{"update a set v=1 from b join c on b.k=c.k", "join in UPDATE"},
		{"delete from a where exists (select * from b join c on b.k=c.k)", "join in DELETE" + alone},
		{"update a set v=1 where k=(select k from b join c on b.k=c.k)", "join in UPDATE" + alone},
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
