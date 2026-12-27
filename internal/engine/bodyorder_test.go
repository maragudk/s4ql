package engine_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"
)

// TestEngine_groupsTogether pins which selects SQLite takes to find the rows of each group together, so that no sort
// orders the groups, by the overflow of a sum and by the group that a LIMIT keeps.
func TestEngine_groupsTogether(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, v int not null, n int) strict, without rowid",
		"insert into t values (1, 9223372036854775807, null), (2, 1, 1), (3, -1, null)",
		"create table p (a int, b int, v int not null, primary key (a, b)) strict, without rowid",
		"insert into p values (1, 1, 9223372036854775807), (1, 2, 1), (1, 3, -1), (2, 0, -1), (2, 3, 1), (3, 3, -9223372036854775808)",
		"create table q (a int, b int, v int not null, primary key (a, b)) strict, without rowid",
		"insert into q values (1, 1, -1), (2, 1, 1), (3, 1, 9223372036854775807), (4, 1, -2)",
		"create table r (k int primary key, g int not null, x real not null) strict, without rowid",
		"insert into r values (1, 1, -1e100), (2, 1, 1e16), (3, 1, -1e16), (4, 1, 1.0), (5, 1, 1e100), (6, 2, 0.5)")
	var many strings.Builder
	for i := range 61 {
		fmt.Fprintf(&many, ", k + %v", i+1)
	}
	const best, kept = ") group by g order by s desc, g limit 1", "select g, sum(x) as s from (select "
	for _, src := range []string{
		// The ORDER BY of the first body of a join.
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a left join r as b on b.k = a.k group by a.k" + best,
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a join r as b on b.k = a.k group by a.k" + best,
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a join r as b on b.k = a.k group by a.k, b.g" + best,
		// A shared body, which a count reads first.
		"with d as (select distinct v from t) select count(*) from d join t on t.k = d.v union all select sum(v) from d",
		"with d as (select distinct v from t) select d.v from d join t on t.k = d.v union all select sum(v) from d",
		// Two names of one column.
		"select sum(n) from (select max(v) as n from (select k as a, k as b, v from t) group by v, a, b)",
		"select sum(n) from (select max(v) as n from (select a, a as c, b, v from p) group by v, b, a, c)",
		"select sum(n) from (select max(v) as n from (select a, b, b as c, v from p) group by b, c)",
		"select sum(n) from (select max(v) as n from (select b, b as c, v from p) group by c, b)",
		"select max(z) as z from (select max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 5.0 order by 1 desc limit 9)",
		"select 1 as one, max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 1, 5.0 order by 1, 2 desc",
		"select 1 as one, max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 1, 5.0 order by 1 desc, 2",
		// A column with one value, before and after the first of the key.
		"select sum(n) from (select max(v) as n from p where b = 3 group by v, a)",
		"select sum(n) from (select max(v) as n from p where a = 1 group by v, b)",
		"select sum(n) from (select max(v) as n from p where a in (1) group by v, b)",
		"select sum(n) from (select max(v) as n from p where a in (1, 2) and b = 3 group by v, a)",
		"select sum(n) from (select max(v) as n from t where n is null group by v, k, n)",
		"select sum(n) from (select max(x.v) as n from p as x left join p as y on y.a = x.a and x.a = 1 group by x.b, x.a)",
		"select sum(n) from (select max(x.v) as n from p as x join p as y on y.a = x.a and x.a = 1 group by x.b, x.a)",
		// What SQLite knows of a column from other conditions than one of the statement's own with a value.
		"select sum(n) from (select max(v) as n from q where a in (a, 1) and b = 1 group by -v, a)",
		"select sum(n) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where b = c and c = 1 group by b, a)",
		"select sum(n) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a having b = 1)",
		"select sum(n) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a having b in (1) and max(v) is not null)",
		"select sum(n) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		"select sum(n) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a > 1 order by a desc, b desc limit 3) where c = cast(1 as integer) group by c, a)",
		"select sum(n) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a > 1 order by a desc, b desc limit 3) where c = 1 group by c, a)",
		"select sum(n) from (select max(y.v) as n from q as x left join q as y on y.a = x.a and y.b = x.b + 0 where x.a > 1 group by y.v, x.a, x.b)",
		"select sum(n) from (select max(v) as n, max(b) as b from (select a, b, v from q order by b desc, a desc limit 9) group by a, b union all select 1, 1) where b = 1",
		"select sum(n) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a union all select 1, 1) where b = 1",
		// A body after a table of which one row is read.
		"select sum(n) from (select max(y.v) as n from q as x left join (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = x.a where x.a = 1 and x.b = 1 group by y.a)",
		// A body after a table whose rows the terms tell apart.
		"select sum(n) from (select max(x.v) as n from t as x left join (select a, b from q order by a desc, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
		// 63 terms, and 64.
		kept + "max(g) as g, x from r group by x, k" + many.String() + best,
		kept + "max(g) as g, x from r group by x, k" + many.String() + ", k + 62" + best,
	} {
		t.Run("should give the answer of SQLite to "+src, func(t *testing.T) {
			want := d.o.runAsWritten(t, src)
			for seed := range uint64(4) {
				d.i.e.SetSeed(seed)
				got := d.i.query(src)
				is.Equal(t, want.String(), got.String(), got.message)
			}
		})
	}
}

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
