package stmt_test

import (
	"maragu.dev/is"
	"maragu.dev/s4ql/internal/sql/stmt"
	"testing"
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
