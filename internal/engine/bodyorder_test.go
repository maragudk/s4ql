package engine_test

import (
	"strings"
	"testing"

	"maragu.dev/is"
)

// TestEngine_bodyArrival pins the order of the rows of a body where the select around it shows it: by which of the two zeros it
// gives, the last bits of a sum, and an overflow.
func TestEngine_bodyArrival(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, a int not null, z real not null, v int not null) strict, without rowid",
		"insert into t values (1, 3, 0.0, 9223372036854775807), (2, 1, -0.0, 2), (3, 2, 0.1, -9223372036854775807), (4, 2, -0.0, 3), (5, 1, 0.0, -3), (6, 3, 0.7, 5), (7, 2, -1e16, 8), (8, 1, 1e16, 1)",
		"create table u (k int primary key, r int not null) strict, without rowid",
		"insert into u values (1, 2), (2, 1), (3, 3)",
	}
	same := func(t *testing.T, srcs ...string) {
		t.Helper()
		d := newDuo(t, 0, setup...)
		for _, src := range srcs {
			for seed := range uint64(4) {
				d.i.e.SetSeed(seed)
				got, want := d.i.query(src), d.o.runAsWritten(t, src)
				is.Equal(t, "", want.err+got.err, src+" "+got.message)
				is.Equal(t, want.String(), got.String(), src)
				is.EqualSlice(t, want.rows, got.rows, src)
			}
		}
	}
	const both = "(select k, a, z from t where k > 3 union all select k, a, z from t where k < 4)"

	t.Run("should read a distinct over a body or a join in the order in which its rows first came", func(t *testing.T) {
		same(t,
			"select min(z), max(z) from (select distinct a, z from "+both+") where a < 3",
			"select min(z) from (select distinct z, a from "+both+")",
			"select sum(z) from (select distinct z, a from "+both+")",
			"select avg(z) from (select distinct a, z from "+both+")",
			"select a, sum(z), min(z) from (select distinct a, z, k from "+both+") group by a order by a",
			"select distinct z from (select distinct z, a from "+both+") order by z",
			"select sum(z) from (select distinct z, a from "+both+" union all select 0.3, 1)",
			"select min(z) from (select distinct z, a from "+both+" where a > 1 union all select z, a from t)",
			"select min(z), sum(z) from (select distinct t.z, t.a from u join t on t.k = u.r)",
			"select sum(z) from (select distinct z, a from (select z, a, k from t order by k desc limit 7))",
			"select max(x.z) from (select distinct z, a from "+both+") as x join u on u.k = x.a where x.z < 0.05",
			"select count(*), count(distinct z) from (select distinct z, a from "+both+")",
		)
	})

	t.Run("should read the groups of a body whose order by keeps them together in that order", func(t *testing.T) {
		const body = "(select k, a, z from t order by a desc, k desc limit 7)"
		same(t,
			"select min(m), sum(m) from (select a, min(z) as m from "+body+" group by a)",
			"select min(m), sum(m) from (select k, min(z) as m from "+body+" group by k)",
			"select min(m), sum(m) from (select min(z) as m from "+body+" group by a, k)",
			"select min(m), sum(m) from (select min(z) as m from "+body+" group by k, a)",
			"select min(m), sum(m) from (select min(z) as m from "+body+" where a = 2 group by a, k)",
			"select min(m), sum(m) from (select min(z) as m from "+body+" where k > 1 group by a + 0)",
			"select min(m), sum(m) from (select max(z) as m from (select a, z from t union select r, 0.0 from u order by 1 desc, 2 limit 9) group by a)",
			"select min(m), sum(m) from (select max(z) as m from (select a, z from t union select r, 0.0 from u) group by a)",
			"select min(m), sum(m) from (select q, min(z) as m from (select a + 0 as q, z, k from t order by q desc, k limit 7) group by q)",
			"select max(m) as m from (select k, a, z from t order by a desc, k desc limit 7) as x join (select 1 as one, -0.0 as m) as y on y.one = 1 group by a union select 5.0 order by 1",
		)
	})

	t.Run("should sort the groups of an arm by the directions of the order by of the compound with as many terms", func(t *testing.T) {
		same(t,
			"select max(z) as z from "+both+" where z <= 0.0 group by a, k - a union select 5.0 order by 1 desc",
			"select max(z) as z from "+both+" where z <= 0.0 group by a union select 5.0 order by 1 desc",
			"select max(z) as z from t where z <= 0.0 group by a union select 5.0 order by 1 desc",
			"select max(z) as z from t where z <= 0.0 group by k union select 5.0 order by 1 desc",
			"select 1 as one, max(z) as z from "+both+" where z <= 0.0 group by a, k union select 1, 5.0 order by 2 desc",
			"select 1 as one, max(z) as z from "+both+" where z <= 0.0 group by a, k union select 1, 5.0 order by 1, 2 desc",
			"select 1 as one, max(z) as z from "+both+" where z <= 0.0 group by a, k union all select 1, 5.0 order by 2 desc, 1 limit 2",
			"select max(z) as z from "+both+" where z <= 0.0 group by a union all select 5.0 union select 6.0 order by 1 desc",
			"select max(z) as z from "+both+" where z <= 0.0 group by a union select 5.0 union all select 6.0 order by 1 desc",
			"select 1 as one, max(t.z) as z from t join u on u.k = t.a where t.z <= 0.0 group by t.a, u.r union select 1, 5.0 order by 2 desc",
			"select 1 as one, max(t.z) as z from t join u on u.k = t.a where t.z <= 0.0 group by t.k, u.r union select 1, 5.0 order by 2 desc",
			"select z from (select max(z) as z from "+both+" where z <= 0.0 group by a union all select 5.0 order by 1 desc limit 3) order by z limit 9",
		)
	})
	t.Run("should give the groups of a table by the columns that it stores first, where the terms are those", func(t *testing.T) {
		for _, by := range []string{"a, k", "k, a", "z, a, k", "v, k", "z, k", "a + 0, k", "a - k, k", "k + 0, k", "k + 0", "a", "a, z", "v, z, a, k"} {
			const from = "select max(z) as m from t where z <= 0.0 group by "
			same(t,
				from+by+" union select 5.0 order by 1",
				from+by+" union select 5.0 order by 1 desc",
				"select 1 as one, max(z) as z from t where z <= 0.0 group by "+by+" union select 1, 5.0 order by 1 desc, 2 desc",
				"select min(m), max(m), sum(m) from ("+from+by+")",
				"select min(m), max(m), sum(m) from (select max(z) as m from t where a = 2 group by "+by+")",
				"select min(m), max(m), sum(m) from (select max(t.z) as m from t join u on u.k = t.a where t.z <= 0.0 group by t."+strings.ReplaceAll(strings.ReplaceAll(by, ", ", ", t."), "- k", "- t.k")+")",
			)
		}
	})
}
