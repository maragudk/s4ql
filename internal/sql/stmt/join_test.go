package stmt_test

import (
	"errors"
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
}

func TestJoinRefusals(t *testing.T) {
	for _, tc := range []struct{ sql, what string }{
		{"select * from a left join b on a.k=b.k", "LEFT join"},
		{"select * from a right join b on a.k=b.k", "RIGHT join"},
		{"select * from a full join b on a.k=b.k", "FULL join"},
		{"select * from a natural join b", "NATURAL join"},
		{"select * from a join b using(k)", "USING clause"},
		{"select * from a,b", "comma join"},
		{"select * from a join b", "join without ON"},
		{"select * from a cross join b", "join without ON"},
		{"select * from a join b on a.k=b.k join c on b.k=c.k", "join of more than two tables"},
		{"select * from a join (select * from b) as c on c.k=a.k", "subquery in FROM"},
		{"select * from a where k=(select k from b join c on b.k=c.k)", "join in a subquery"},
		{"update a set v=1 from b join c on b.k=c.k", "join in UPDATE"},
		{"delete from a where exists (select * from b join c on b.k=c.k)", "join in DELETE"},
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
