package engine_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

// TestEngine_groupsTogether pins which selects SQLite takes to find the rows of each group together, so that no sort
// orders the groups, by the zero that a min gives of several.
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
	const best, kept = ") group by g order by s desc, g limit 1", "select g, min(x * 0.0) as s from (select "
	for _, src := range []string{
		// The ORDER BY of the first body of a join.
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a left join r as b on b.k = a.k group by a.k" + best,
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a join r as b on b.k = a.k group by a.k" + best,
		kept + "max(b.g) as g, max(b.x) as x from (select k from r order by k desc limit 6) as a join r as b on b.k = a.k group by a.k, b.g" + best,
		// A shared body, which a count reads first.
		"with d as (select distinct v from t) select count(*) from d join t on t.k = d.v union all select min(v * 0.0) from d",
		"with d as (select distinct v from t) select d.v from d join t on t.k = d.v union all select min(v * 0.0) from d",
		// Two names of one column.
		"select min(n * 0.0) from (select max(v) as n from (select k as a, k as b, v from t) group by v, a, b)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as c, b, v from p) group by v, b, a, c)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from p) group by b, c)",
		"select min(n * 0.0) from (select max(v) as n from (select b, b as c, v from p) group by c, b)",
		"select max(z) as z from (select max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 5.0 order by 1 desc limit 9)",
		"select 1 as one, max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 1, 5.0 order by 1, 2 desc",
		"select 1 as one, max(v * 0.0) as z from (select k as a, k as b, v from t) group by a, b union select 1, 5.0 order by 1 desc, 2",
		// A column with one value, before and after the first of the key.
		"select min(n * 0.0) from (select max(v) as n from p where b = 3 group by v, a)",
		"select min(n * 0.0) from (select max(v) as n from p where a = 1 group by v, b)",
		"select min(n * 0.0) from (select max(v) as n from p where a in (1) group by v, b)",
		"select min(n * 0.0) from (select max(v) as n from p where a in (1, 2) and b = 3 group by v, a)",
		"select min(n * 0.0) from (select max(v) as n from t where n is null group by v, k, n)",
		"select min(n * 0.0) from (select max(x.v) as n from p as x left join p as y on y.a = x.a and x.a = 1 group by x.b, x.a)",
		"select min(n * 0.0) from (select max(x.v) as n from p as x join p as y on y.a = x.a and x.a = 1 group by x.b, x.a)",
		// What SQLite knows of a column from other conditions than one of the statement's own with a value.
		"select min(n * 0.0) from (select max(v) as n from q where a in (a, 1) and b = 1 group by -v, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a > 1 order by a desc, b desc limit 3) where c = 1 group by c, a)",
		"select min(n * 0.0) from (select max(y.v) as n from q as x left join q as y on y.a = x.a and y.b = x.b + 0 where x.a > 1 group by y.v, x.a, x.b)",
		"select min(n * 0.0) from (select max(v) as n, max(b) as b from (select a, b, v from q order by b desc, a desc limit 9) group by a, b union all select 1, 1) where b = 1",
		// A body after a table whose rows the terms tell apart.
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q order by a, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q order by a, b desc limit 9) as y on y.a = x.k group by x.k, -x.v, y.a)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q where a <> 2 order by a, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q where a <> 1 order by a, b desc limit 9) as y on y.a = x.k group by y.a, -x.v, x.k)",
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

// TestEngine_groupsUnsure pins that a select over an ordered body is refused where only the way in which SQLite rewrites the statement
// decides whether it sorts the groups, and that it gives SQLite's answer where nothing hangs on that.
func TestEngine_groupsUnsure(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, v int not null, n int) strict, without rowid",
		"insert into t values (1, 9223372036854775807, null), (2, 1, 1), (3, -1, null)",
		"create table q (a int, b int, v int not null, primary key (a, b)) strict, without rowid",
		"insert into q values (1, 1, -1), (2, 1, 1), (3, 1, 9223372036854775807), (4, 1, -2)")
	for _, src := range []string{
		// What SQLite knows of a column from another condition than one with a constant.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where b = c and c = 1 group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a having b = 1)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a having b in (1) and max(v) is not null)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a > 1 order by a desc, b desc limit 3) where c = cast(1 as integer) group by c, a)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a union all select 1, 1) where b = 1",
		"select min(n * 0.0) from (select max(y.v) as n from q as x left join (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = x.a where x.a = 1 and x.b = 1 group by y.a)",
		// The HAVING of a grouped select around it, and a WHERE outside that.
		"select b, min(n * 0.0) from (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) group by b having b = 1",
		"select s from (select b, min(n * 0.0) as s from (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) group by b) where b = 1",
		"select b, min(z) as z from (select max(iif(a = 1, 0.0, -0.0)) as z, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) group by b having b = 1",
		// A named body that two places read.
		"with d as (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) select min(n * 0.0) from d where b = 1 union all select count(*) from d",
		// A value that is random, of another affinity, or of a subquery.
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = length(randomblob(1))",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = cast(1 as integer) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = (select k from t where k = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where c in (cast(1 as integer)) group by c, a)",
		// Two conditions on one column, and one that takes its value from another.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where c = cast(1 as integer) and c = 1 group by c, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) where c = b + 0 and b = 1 group by c, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 or b = 1 group by b, a)",
		// The ON of a join, inside and around it.
		"select min(n * 0.0) from (select max(y.v) as n from t as x left join (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = 1 where x.k = 1 group by y.c, y.b, y.a having y.c = y.b)",
		"select min(n * 0.0) from (select max(y.v) as n from t as x left join (select a, b, b as c, v from q where a < 4 order by a desc, b desc limit 3) as y on y.c = x.k where x.k = 1 group by x.k, y.b, y.a having y.b = x.k + 0)",
		"select min(y.n * 0.0) from t as x join (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = x.k where x.k = 1",
		"select min(y.n * 0.0) from t as x left join (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = 1 where x.k = 1",
		"select min(n * 0.0) from (select max(x.v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as x left join t as y on x.b = 1 and y.k = 1 where y.k > 0 group by x.b, x.a)",
		// Two names of one column.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) where b = 1 group by b, c, a)",
		// A body that only gives on the rows of another: SQLite writes it into the select, with its conditions, constants, and joins.
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1) as y left join q as x on x.a = y.a and x.b = 9 group by y.b, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, 1 as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.c, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, b as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 where y.c = 1 group by y.b, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select s.a, s.v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as s left join q as r on r.a = s.a and r.b = 9) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		// An EXISTS, of which SQLite makes a join.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t where t.k = y.b and t.k = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t where t.k = 1 and y.b = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y where exists (select 1 from t where t.k = y.b and t.k = 1)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as s where exists (select 1 from t where t.k = 1 and s.b = 1)) group by b, a)",
		// A column around the groups that has one value itself.
		"select min(y.n * 0.0) from (select 1 as c, k from t) as x join (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = x.c where x.k = 1",
		"select min(y.n * 0.0) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y join t as x on x.k = y.b where x.k = 1",
		// A computed column of a body that only gives on.
		"select min(n * 0.0) from (select max(y.v) as n from (select b + 0 as c, a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y join t as x on x.k = y.a where y.c = 1 group by y.c, y.a)",
		// A column that the body gives twice.
		"select min(n * 0.0) from (select max(v) as n from (select a as d, a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a as d, a, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by d desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, a as d, b, v from q where a < 4 order by d desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by q.a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a as a, a as d, b, v from q where a < 4 order by q.a desc, b desc limit 3) group by d)",
		"select min(n * 0.0) from (select max(v) as n from (select a as c, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by c)",
		"select min(n * 0.0) from (select max(v) as n from (select a as c, a as d, b, v from q where a < 4 order by a desc, b desc limit 3) group by d)",
		// A position, and a *, beside another column of the name.
		"select min(n * 0.0) from (select max(v) as n from (select a, a, b, v from q where a < 4 order by 1 desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select *, b as a from q where a < 4 order by a desc, b desc limit 3) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select q.*, a as c from q where a < 4 order by c desc, b desc limit 3) group by c)",
		// A body without an ORDER BY before the ordered one of a join.
		"select min(n * 0.0) from (select max(y.v) as n from (select k from t where k = 1) as x left join (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y on y.b = x.k group by x.k, y.b, y.a having y.b = x.k + 0)",
		// A key of the table before the body, after a column that has one value for each row of the table: SQLite gives the groups by the key alone.
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by y.a, x.k)",
		"select min(n * 0.0) from (select max(y.v) as n from t as x left join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by y.a, x.k)",
		// An equality that does not hold for every row: in the ON of a left join, and on one side of an OR.
		"select min(n * 0.0) from (select max(x.v) as n from t as x left join (select a, b from q order by b, a limit 3) as y on y.a = 1 and y.b = x.k group by y.a, x.k)",
		"select min(n * 0.0) from (select max(x.v) as n from t as x cross join (select k, v from t order by k limit 3) as y on y.v = x.v where x.v = 1 or x.n is null group by y.v, x.k)",
		// An EXISTS that SQLite reads before the body.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where exists (select 1 from t where t.k > 0 and t.n >= y.b) group by a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as s where exists (select 1 from t where t.k > 0)) as y group by a)",
		// A held body that SQLite reads backward for the order of its groups.
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by 1, a limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b desc limit 3",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k < 3 group by y.b",
		"with w as (select a, b, v from q order by b desc, a desc limit 9) select b, s from (select b, min(v * 0.0) as s from w group by b order by b limit 5) union all select 0, count(*) from w",
		"with w as (select a, b, v from q order by b desc, a desc limit 9), u as (select b, min(v * 0.0) as s from w group by b order by b limit 5) select s from u union all select count(*) from u",
		"select x.k, 0 from t as x union select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by 1",
		// A window function, for which SQLite can drop the ORDER BY.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v, row_number() over (order by a desc, b desc) as r from q where a < 4 order by a desc, b desc limit 3) group by a)",
		// A computed column and a column twice in a body that only gives on, which a constant keeps apart.
		"select min(n * 0.0) from (select max(v) as n from (select a, b + 0 as c, v, 1 as d from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) where c = 1 group by c, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b as c, v, 1 as d from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, v, 1 as c from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) group by c, a)",
	} {
		t.Run("should refuse "+src, func(t *testing.T) {
			is.True(t, d.o.prepare(t, src) == nil)
			for seed := range uint64(4) {
				d.i.e.SetSeed(seed)
				got := d.i.query(src)
				is.Equal(t, "not supported", got.err)
				is.True(t, strings.Contains(got.message, ": GROUP BY over a CTE or a subquery in FROM with ORDER BY whose order shows and is not certain"), got.message)
			}
		})
	}
	for _, src := range []string{
		// A constant, a parameter's place, and a term that the ORDER BY has first.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 and a > 0 group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a, b having b = 1)",
		"select min(n * 0.0) from (select max(v) as n, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a) where a = 1",
		// The two orders are one.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q order by a, b limit 3) group by b, a having b = 1)",
		"select min(n * 0.0) from (select max(v) as n, b from (select a, b, v from q order by b, a limit 3) group by b, a) where b = 1",
		// A join on the key around the groups.
		"select min(y.n * 0.0) from (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y join t as x on x.k = y.b",
		"select x.k, max(y.n) from t as x join (select max(v) as n, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) as y on y.b = x.k group by x.k",
		// A list of more than one value, and a subquery.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b in (1, 2) group by b, a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b in (select k from t) group by b, a)",
		// A constant beside a left join of another table, and an EXISTS that says nothing of a term.
		"select min(n * 0.0) from (select max(r.v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as r left join t as x on x.k = r.a where r.b = 1 group by r.b, r.a)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) as y where not exists (select 1 from t where t.k = 9 and y.b = 1) group by b, a)",
		// A term that stands twice under two names.
		"select b, min(n * 0.0) from (select max(v) as n, b from (select a, b, a as d, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) group by a, d, b) group by b having b = 1",
		// A position beside a computed column.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, b + 0 as c, v from q where a < 4 order by 1 desc, b desc limit 3) group by a)",
		// An equality that says nothing of its column.
		"select b, min(n * 0.0) from (select max(v) as n, c as b from (select a, b + 0 as b, b as c, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) where b = c group by c, a) group by b",
		// A body that shows one column twice below the ordered one.
		"select min(n * 0.0) from (select max(v) as n from (select a, c, b, v from (select a, a as c, b, v from q) where a < 4 order by a desc, b desc limit 3) group by a)",
		// Groups that an ORDER BY of their own puts in one order.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a order by a desc, b limit 9)",
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a order by count(*), b, a limit 9)",
		"select min(n * 0.0) from (select a as c, max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where b = 1 group by b, a order by c, b limit 9)",
		// A common table expression that is read once.
		"with w as (select b, a, v from q order by b desc, a desc limit 9) select b, min(v * 0.0) from w group by b",
		// A body that SQLite cannot read backward, or whose rows the groups do not show.
		"select b, min(v * 0.0) from (select b, a, v from q order by b desc, a desc limit 9) group by b order by b",
		"select y.b, count(y.v), max(y.v) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by b desc, a desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b desc",
		"select y.b, min(y.v * 0.0) from t as x left join (select b, a, v from q order by a desc, b desc limit 9) as y on y.b = x.k where x.k = 1 group by y.b order by y.b",
		// The key of the table before the body, first of the terms or under an ORDER BY of their own.
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by x.k, y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by b desc, a desc limit 9) as y on y.a = x.n group by y.a, x.k order by y.a, x.k limit 9)",
		// A term with the value of a column of the ordered body.
		"select min(n * 0.0) from (select max(y.v) as n from t as x join (select a, b, v from q order by a, b desc limit 4) as y on y.b = x.k group by x.k, x.n, y.a)",
		// The largest of integers.
		"select max(n), min(n) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		// A body that only gives on the rows of another.
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select v, a from (select v, b, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3))) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, b, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where v <> 2) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a + 0 as c, a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select distinct a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 group by y.a)",
		"select min(n * 0.0) from (select max(y.v) as n from (select a, v from (select a, b, v from q where a < 4 order by a desc, b desc limit 3)) as y left join q as x on x.a = y.a and x.b = 9 where y.v <> 5 group by y.a)",
		// Nothing shows the order.
		"select count(*), count(distinct n) from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1",
		"select n from (select max(v) as n, b from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by b, a) where b = 1 order by n",
		// The condition says nothing of a term.
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) where v = 1 group by b, a)",
		"select min(y.n * 0.0) from (select max(v) as n, a from (select a, b, v from q where a < 4 order by a desc, b desc limit 3) group by a) as y join t as x on x.k = y.a",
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

// TestEngine_groupsUnsureEarly pins that the refusal comes before any row of an arm before it.
func TestEngine_groupsUnsureEarly(t *testing.T) {
	d := newDuo(t, 0, "create table q (a int, b int, v int not null, primary key (a, b)) strict, without rowid", "insert into q values (1, 1, -1), (2, 1, 1)")

	for _, src := range []string{
		"select min(n * 0.0) from (select max(v) as n from (select a, b, v from q order by a desc, b limit 3) group by b, a having b = 1)",
	} {
		t.Run("should refuse, before the row of the first arm, "+src, func(t *testing.T) {
			_, err := d.i.c.QueryNamed(t.Context(), "select 0 union all "+src, nil)
			var refused *stmt.NotSupportedError
			is.True(t, errors.As(err, &refused), fmt.Sprint(err))
		})
	}
}

// TestEngine_bodyArrival pins the order of the rows of a body where the select around it shows it: by which of the two zeros it
// gives.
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
			"select max(z) from (select distinct z, a from "+both+")",
			"select min(z) from (select distinct a, z from "+both+")",
			"select a, max(z), min(z) from (select distinct a, z, k from "+both+") group by a order by a",
			"select distinct z from (select distinct z, a from "+both+") order by z",
			"select max(z) from (select distinct z, a from "+both+" union all select 0.3, 1)",
			"select min(z) from (select distinct z, a from "+both+" where a > 1 union all select z, a from t)",
			"select min(z), max(z) from (select distinct t.z, t.a from u join t on t.k = u.r)",
			"select max(z) from (select distinct z, a from (select z, a, k from t order by k desc limit 7))",
			"select max(x.z) from (select distinct z, a from "+both+") as x join u on u.k = x.a where x.z < 0.05",
			"select count(*), count(distinct z) from (select distinct z, a from "+both+")",
		)
	})

	t.Run("should read the groups of a body whose order by keeps them together in that order", func(t *testing.T) {
		const body = "(select k, a, z from t order by a desc, k desc limit 7)"
		same(t,
			"select min(m) from (select a, min(z) as m from "+body+" group by a)",
			"select min(m) from (select k, min(z) as m from "+body+" group by k)",
			"select min(m) from (select min(z) as m from "+body+" group by a, k)",
			"select min(m) from (select min(z) as m from "+body+" group by k, a)",
			"select min(m) from (select min(z) as m from "+body+" where a = 2 group by a, k)",
			"select min(m) from (select min(z) as m from "+body+" where k > 1 group by a + 0)",
			"select min(m) from (select max(z) as m from (select a, z from t union select r, 0.0 from u order by 1 desc, 2 limit 9) group by a)",
			"select min(m) from (select max(z) as m from (select a, z from t union select r, 0.0 from u) group by a)",
			"select min(m) from (select q, min(z) as m from (select a + 0 as q, z, k from t order by q desc, k limit 7) group by q)",
			"select max(m) as m from (select k, a, z from t order by a desc, k desc limit 7) as x join (select 1 as one, -0.0 as m) as y on y.one = 1 group by a union select 5.0 order by 1 desc",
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
				"select min(m), max(m) from ("+from+by+")",
				"select min(m), max(m) from (select max(z) as m from t where a = 2 group by "+by+")",
				"select min(m), max(m) from (select max(t.z) as m from t join u on u.k = t.a where t.z <= 0.0 group by t."+strings.ReplaceAll(strings.ReplaceAll(by, ", ", ", t."), "- k", "- t.k")+")",
			)
		}
	})
}

// TestEngine_groupsOfArms pins that SQLite sorts the groups over the rows of a UNION ALL, whatever order its arms have.
func TestEngine_groupsOfArms(t *testing.T) {
	const (
		first  = "(select k, v, z from (select k, v, z from t order by k desc limit 9) union all select 5, 0, 2.0)"
		second = "(select 5 as k, 0 as v, 2.0 as z union all select k, v, z from (select k, v, z from t order by k desc limit 9))"
	)
	for _, src := range []string{
		"select min(n * 0.0) as s from (select k, max(v) as n from FROM group by k)",
		"select n, count(*) as c from (select k, max(z) as n from FROM group by k) group by n",
		"select distinct n from (select k, max(z) as n from FROM where k < 9 group by k)",
		"with x as (select k, max(v) as n from FROM group by k) select min(n * 0.0), count(*) from x",
		"select min(n * 0.0) from (select max(v) as n from FROM group by k, v)",
		"select max(z) from (select max(z) as z from FROM where z <= 0.0 group by k union select -1.0 order by 1 desc limit 9)",
		"select max(z) from (select z, count(*) over () as n from (select max(z) as z from FROM where z <= 0.0 group by k))",
		// A body that gives on the rows of the UNION ALL.
		"select min(n * 0.0) from (select k, max(v) as n from (select k, v from FROM where v <> 7) group by k)",
		// One arm of three, and an arm in an arm.
		"select min(n * 0.0) from (select k, max(v) as n from (select k, v, z from FROM union all select 6, 0, 1.0) group by k)",
		"select min(n * 0.0) from (select x.k, max(x.v) as n from FROM as x group by x.k)",
	} {
		for _, from := range []string{first, second} {
			src := strings.ReplaceAll(src, "FROM", from)
			t.Run("should give the answer of SQLite to "+src, func(t *testing.T) {
				d := newDuo(t, 0, "create table t (k int primary key, v int not null, z real not null) strict, without rowid",
					"insert into t values (1, 9223372036854775807, 0.0), (2, 1, 1.0), (3, -1, -0.0)",
					"create table d (k int primary key, v int, z real) strict, without rowid")
				d.draws(false, src)
			})
		}
	}

	t.Run("should store no row where the sum of such groups overflows in SQLite", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, v int not null, z real not null) strict, without rowid",
			"insert into t values (1, 9223372036854775807, 0.0), (2, 1, 1.0), (3, -1, -0.0)",
			"create table d (k int primary key, v int) strict, without rowid")
		d.run("insert into d select 1, sum(n) from (select k, max(v) as n from " + first + " group by k)").is("1/1: integer overflow")
		d.same()
	})
}

// TestEngine_groupsBesideWindow pins that the groups beside a window function come ascending, whatever ORDER BY the compound around them has.
func TestEngine_groupsBesideWindow(t *testing.T) {
	d := newDuo(t, 0,
		"create table w (k int primary key, v int not null) strict, without rowid",
		"insert into w values (1, -1), (2, 1)")
	for _, from := range []string{"(select k, v from w order by k desc limit 9)", "(select k, v from w order by k limit 9)", "w"} {
		for _, over := range []string{", count(*) over () as n", ", 1 as n"} {
			for _, by := range []string{"1 desc, 2", "1, 2", "2 desc, 1 desc"} {
				for _, compound := range []string{"union", "union all"} {
					src := fmt.Sprintf("select min(z) from (select v * 0.0 as z%v from %v group by v, k %v select 2.0, 1 order by %v limit 9)", over, from, compound, by)
					t.Run("should give the answer of SQLite to "+src, func(t *testing.T) {
						d.draws(false, src)
					})
				}
			}
		}
	}

	t.Run("should give the zero of the first group in a UNION itself", func(t *testing.T) {
		d.draws(false, "select v * 0.0 as z, count(*) over () as n from w group by v, k union select 2.0, 1 order by 1 desc, 2")
	})
}
