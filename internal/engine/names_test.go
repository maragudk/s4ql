package engine_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// named is a database for the names of a statement: b shares k with a, and g is a column of a alone.
func named(t *testing.T) *duo {
	t.Helper()
	return newDuo(t, 0,
		"create table a (k int primary key, g int, v text, r real) strict, without rowid",
		"create table b (k int primary key, h int, x int) strict, without rowid",
		"create table e (k int primary key, h int) strict, without rowid",
		"create table one (m int primary key) strict, without rowid",
		"create index ag on a (g)",
		"insert into a values (1, 2, 'b', 1.5)", "insert into a values (2, 1, 'c', 0.5)",
		"insert into a values (3, 2, 'a', 2.5)", "insert into a values (4, null, 'a', -2.5)",
		"insert into b values (1, 2, 7)", "insert into b values (2, 1, 5)", "insert into b values (3, 1, 4)",
		"insert into one values (1)")
}

// checkNamed requires of each statement SQLite's rows in SQLite's order, its columns, and its error
// with its offset. fails is whether SQLite must give an error.
func checkNamed(t *testing.T, d *duo, fails bool, statements ...string) {
	t.Helper()
	for _, src := range statements {
		want := d.o.runAsWritten(t, src)
		is.Equal(t, fails, want.err != "", src+": "+want.err)
		got := d.i.queryValues(src, nil)
		is.Equal(t, fmt.Sprint(want.err, " at ", want.offset), fmt.Sprint(got.err, " at ", got.offset), src+": "+got.message)
		is.Equal(t, want.columns, got.columns, src)
		is.EqualSlice(t, want.rows, got.rows, src)
	}
}

func TestNameOrder(t *testing.T) {
	t.Run("should give the error of the clause that SQLite resolves first: the select list, HAVING, WHERE, ON, ORDER BY, GROUP BY", func(t *testing.T) {
		checkNamed(t, named(t), true,
			"select no1 from a join b on b.k = a.k and no3 = 1 where no2 = 1 order by no4",
			"select a.k from a join b on b.k = a.k and no3 = 1 where no2 = 1 order by no4",
			"select a.k from a left join b on b.k = a.k and no3 = 1 where no2 = 1 order by no4",
			"select a.k from a join b on b.k = a.k and no3 = 1 order by no4",
			"select a.k from a left join b on b.k = a.k and no3 = 1 order by no4",
			"select count(*) from a join b on b.k = a.k and no3 = 1 where no2 = 1 group by no5 having count(no1) = 1 order by count(no4)",
			"select count(*) from a join b on b.k = a.k and no3 = 1 where no2 = 1 group by no5 order by count(no4)",
			"select count(*) from a join b on b.k = a.k and no3 = 1 group by no5 order by count(no4)",
			"select count(*) from a join b on b.k = a.k group by no5 order by count(no4)",
			"select count(*) from a join b on b.k = a.k group by no5 order by count(*)",
		)
	})

	t.Run("should stop at the operator that joins the conditions of ON, or conditions in parentheses, after a missing name in a test for NULL", func(t *testing.T) {
		checkNamed(t, named(t), true,
			"select x.k from a x join b y on exists (select no2 from one) and y.k = x.k where y.no1 is null",
			"select x.k from a x join b y on exists (select no2 from one) where y.no1 is null",
			"select x.k from a x left join b y on y.no2 is null and y.k = x.k where y.no1 is null",
			"select x.k from a x join b y on y.no2 is null where y.no1 is null",
			"select x.k from a x join b y on y.no3 is null and y.no4 is null where no1 is null and no2 is null",
			"select x.k from a x join b y on y.k = x.k where y.no1 is null and (no2 is null and no3 is null)",
			"select k from a where no1 is null and (no2 is null and no3 is null)",
			"select k from a where no1 is null and ((no2 is null) and no3 is null)",
			"select k from a where no1 is null and ((no2 is null))",
			"select k from a where (no1 is null and no2 is null) and no3 is null",
			"select k from a where no1 is null or (no2 is null or no3 is null)",
			"select k from a where no1 is null or no2 is null or no3 is null",
			"select k from a where k = 1 or (no2 is null or (no3 is null or no4 is null))",
			"select k from a where (no1 is null and no2 is null) or (no3 is null or no4 is null)",
			"select k from a where k = 1 and (no2 is null and (no3 is null and no4 is null))",
		)
	})

	t.Run("should look the tables of the subqueries of WHERE up before those of ON", func(t *testing.T) {
		checkNamed(t, named(t), true,
			"select x.k from a x join b y on exists (select m from t2) where exists (select m from t1) and y.k = x.k",
			"select x.k from a x join b y on y.k = x.k and x.k = (select m from t2) where x.k = (select m from t1)",
			"select x.k from a x left join b y on y.k = x.k and x.k = (select m from t2) where x.k = (select m from t1)",
			"select x.k, exists (select m from t3) from a x join b y on exists (select m from t2) where exists (select m from t1) and y.k = x.k",
			"select x.k from a x join b y on exists (select m from t2) and y.k = x.k",
		)
	})

	t.Run("should take a bare name that one table of a join has, and give SQLite's error for one that both have", func(t *testing.T) {
		d := named(t)
		checkNamed(t, d, false,
			"select g, h from a join b on b.k = a.k order by a.k",
			"select a.k from a join b on b.k = a.k and h > 1 where g > 1 order by g, a.k",
			"select g, count(*) from a join b on b.k = a.k group by g order by g",
			"select * from a join b on b.k = a.k order by k",
		)
		checkNamed(t, d, true,
			"select k from a join b on b.k = a.k",
			"select a.k from a join b on b.k = a.k where k = 1",
			"select a.k from a join b on b.k = a.k and k = 1",
			"select a.k from a join b on b.k = a.k order by k",
			"select count(*) from a join b on b.k = a.k group by k",
			"select a.k as k, count(*) from a join b on b.k = a.k group by k",
			"select a.k as k, count(*) from a join b on b.k = a.k group by k order by k",
		)
	})
}

func TestNameOrder_chain(t *testing.T) {
	// c shares k with a and b, and h with b alone.
	chained := func(t *testing.T) *duo {
		d := named(t)
		for _, src := range []string{"create table c (k int primary key, h int, z int) strict, without rowid", "insert into c values (1, 5, 1)", "insert into c values (3, 1, null)"} {
			d.run(src).ok()
		}
		return d
	}

	t.Run("should resolve the ONs of a join of several tables after WHERE and in the order of the text, inner and left", func(t *testing.T) {
		d := chained(t)
		clauses := []string{"list", "having", "where", "on1", "on2", "on3", "order", "group"}
		for _, joins := range [][3]string{{"join", "join", "join"}, {"left join", "left join", "left join"}, {"left join", "join", "left join"}, {"join", "left join", "join"}} {
			for _, test := range []string{" = 1", " is null"} {
				for first, clause := range clauses {
					// Every clause from this one on has a wrong name: a column or a table that is missing, or one that is ambiguous.
					name := func(clause string) string {
						at := slices.Index(clauses, clause)
						return map[bool]string{true: []string{"no_" + clause, "x.no_" + clause, "no_" + clause + ".k", "k", "h"}[at%5], false: "x.k"}[at >= first]
					}
					src := "select max(" + name("list") + ") from a x " + joins[0] + " b y on y.k = x.k and " + name("on1") + test + " " + joins[1] + " c z on z.k = y.k and " + name("on2") + test +
						" " + joins[2] + " e w on w.k = x.k and " + name("on3") + test + " where " + name("where") + test + " group by " + name("group") + " having max(" + name("having") + ") = 1 order by max(" + name("order") + ")"
					checkNamed(t, d, true, src)
					is.True(t, strings.HasSuffix(d.o.runAsWritten(t, src).err, ": "+name(clause)), src)
				}
			}
		}
	})

	t.Run("should stop at the operator that joins the conditions of a later ON after a missing name in a test for NULL", func(t *testing.T) {
		checkNamed(t, chained(t), true,
			"select x.k from a x join b y on n1 is null join c z on n2 is null",
			"select x.k from a x join b y on n1 is null join c z on n2 is null and n3 is null",
			"select x.k from a x left join b y on n1 is null left join c z on n2 is null and n3 is null",
			"select x.k from a x join b y on n1 is null left join c z on n2 is null or n3 is null",
			"select x.k from a x left join b y on n1 is null join c z on (n2 is null and n3 is null)",
			"select x.k from a x join b y on n1 is null and n4 is null join c z on n2 is null and n3 is null",
			"select x.k from a x join b y on n1 is null and n4 is null left join c z on n2 is null",
			"select x.k from a x left join b y on n1 is null join c z on y.k = x.k left join e w on n2 is null and n3 is null",
			"select x.k from a x join b y on n1 is null and y.k = x.k join c z on n2 is null where n0 is null",
			"select x.k from a x join b y on n1 is null left join c z on n2 is null where n0 is null",
		)
	})

	t.Run("should look up the tables of FROM first, then those of the subqueries of WHERE, and then those of each ON", func(t *testing.T) {
		checkNamed(t, chained(t), true,
			"select x.k from t0 x join b y on y.k = x.k join t1 z on z.k = no",
			"select no from a x join b y on y.k = x.k join t1 z on z.k = no",
			"select x.k, q.* from a x join b y on y.k = x.k join c z on z.k = no",
			"select x.k from a x join b y on y.k = x.k and exists (select m from t2) join c z on z.k = y.k and exists (select m from t3) where exists (select m from t1)",
			"select x.k from a x left join b y on y.k = x.k and exists (select m from t2) left join c z on z.k = y.k and exists (select m from t3)",
			"select x.k from a x left join b y on y.k = x.k and exists (select n1 from one) left join c z on z.k = y.k and exists (select n2 from one)",
		)
	})

	t.Run("should take a bare name that one table has, and give SQLite's error for one that two or all have", func(t *testing.T) {
		d := chained(t)
		const from = " from a join b on b.k = a.k left join c on c.k = b.k"
		checkNamed(t, d, false,
			"select g, x, z"+from+" where x > 1 order by z, g, a.k",
			"select z, count(*)"+from+" group by z order by z",
			"select a.k from a join b on b.k = a.k left join c on c.k = b.k and x > 4 and z = 1 order by g, a.k",
		)
		checkNamed(t, d, true,
			"select h"+from, "select k"+from, "select a.k"+from+" and h = 1", "select a.k"+from+" and k = 1", "select a.k"+from+" where h = 1", "select a.k"+from+" order by h",
			"select count(*)"+from+" group by h", "select c.z as h, count(*)"+from+" group by h order by h", "select a.k from a join b on b.k = a.k and h = 1 join c on c.k = a.k",
		)
	})

	t.Run("should count the columns of the * of each table in a position, and find an alias before a column", func(t *testing.T) {
		d := chained(t)
		const from = " from a join b on b.k = a.k left join c on c.k = b.k"
		checkNamed(t, d, false,
			"select *"+from+" order by 6 desc, 1", "select *"+from+" order by 10, 8 desc, 1", "select *"+from+" order by h, k desc",
			"select a.*, c.*, b.*"+from+" order by 7, k", "select c.*, b.*, a.*"+from+" order by k, h desc, 4",
			"select b.*, 0 - a.k as z, c.*"+from+" order by z, 1", "select c.*, 0 - a.k as z, b.*"+from+" order by z, 5", "select a.k, c.*, b.h + 1 as n"+from+" order by n desc, 1",
			"select c.z as n, count(*)"+from+" group by n order by n", "select b.h + 1 as n, c.z, count(*)"+from+" group by 2, n order by 1 desc, c.z", "select c.z, max(b.h) as m"+from+" group by 1 order by m, 1",
			"select a.v as x, b.x as v, c.z as g"+from+" order by x, v, g, a.k",
			"select a.k as n, b.k as m, c.k as l from a left join b on b.k = a.k left join c on c.k = b.k join e on e.k = a.k order by l, 1",
		)
		checkNamed(t, d, true,
			"select *"+from+" order by 11", "select a.*, c.*"+from+" order by 8", "select b.*, c.*, a.k"+from+" order by 7, 8", "select c.z, count(*)"+from+" group by 3", "select c.z, count(*)"+from+" group by 0, no order by 3",
		)
	})
}

func TestOrderByPosition(t *testing.T) {
	t.Run("should order by the result column at the position, over every kind of select list", func(t *testing.T) {
		checkNamed(t, named(t), false,
			"select v, k from a order by 1, 2",
			"select v, k from a order by 1 desc, 2",
			"select v, k from a order by 2 desc",
			"select v as k, k as v from a order by 1, 2",
			"select g + 1, k from a order by 1 desc, 2",
			"select g + 1 as n, k from a order by n, 2",
			"select 5, k from a order by 1, 2 desc",
			"select k is null, k from a order by 1, 2 desc",
			"select exists (select m from one), k from a order by 1, 2 desc",
			"select * from a order by 3, 1",
			"select * from a order by 2 desc, 1 desc",
			"select *, 0 - k as n from a order by 5",
			"select *, 0 - k from a where k > 1 order by 5 desc",
			"select 0 - k, * from a order by 1",
			"select 0 - k, * from a order by 4, 2",
			"select *, * from a order by 7, 5",
			"select k from a order by 1 limit 2",
			"select * from a order by 1 desc limit 2",
			"select k, g + 1 from a order by 2 desc, 1 limit 2",
			"select a.*, b.* from a join b on b.k = a.k order by 6, 1",
			"select b.*, a.* from a join b on b.k = a.k order by 5, 4",
			"select b.*, 0 - a.k, a.* from a join b on b.k = a.k order by 4",
			"select a.k, h from a join b on b.k = a.k order by 2, 1",
			"select a.* from a order by 3, 1",
			"select x.v, x.k from a x order by 1, 2",
			"select distinct g from a order by 1",
			"select distinct g from a order by 1 desc limit 2",
			"select distinct v, g from a order by 2, 1",
			"select distinct g + 1, v from a order by 1, 2",
			"select distinct * from b order by 3",
			"select k from a where k = (select k from b order by 1 limit 1)",
			"select k from a where k = (select k from b order by 1 desc limit 1)",
			"select k from a where k = (select * from one order by 1 limit 1)",
			"select k from a where exists (select h, 5 from b order by 1, 2) order by 1",
			"select k from a where exists (select *, k from b order by 4, 2) order by 1",
		)
	})

	t.Run("should order by an alias after a *, and by a column of the * of its name before it", func(t *testing.T) {
		checkNamed(t, named(t), false,
			"select *, 0 - k as n from a order by n",
			"select *, 0 - k as k from a order by k",
			"select *, 0 - k as g from a order by g, k",
			"select *, g as w from a order by w, k",
			"select *, 0 - k as n, k as n from a order by n",
			"select 0 - k as k, * from a order by k",
			"select 0 - k as n, *, k as n from a order by n",
			"select b.*, 0 - a.k as g, a.* from a join b on b.k = a.k order by g",
			"select b.*, 0 - a.k as k from a join b on b.k = a.k order by k",
			"select a.*, 0 - a.k as h, b.* from a join b on b.k = a.k order by h",
			"select distinct *, 0 - k as n from b order by n",
			"select *, k as i from a order by i desc limit 2",
		)
	})

	t.Run("should give SQLite's error for a position out of range, after the names of the clause for one above the list", func(t *testing.T) {
		checkNamed(t, named(t), true,
			"select k, v from a order by 0", "select k, v from a order by -1", "select k, v from a order by - 2",
			"select k, v from a order by 3", "select k, v from a order by k, 3", "select k, v from a order by 65535",
			"select k, v from a order by 65536", "select k, v from a order by 2147483647", "select k, v from a order by -2147483647",
			"select k, v from a order by 3, no", "select k, v from a order by 0, no", "select k, v from a order by no, 0",
			"select k, v from a order by 65535, no", "select k, v from a order by 65536, no",
			"select k, v from a order by 3, 0", "select k, v from a order by 3, 4",
			"select no from a order by 3", "select k from a where no = 1 order by 3",
			"select * from a order by 5", "select * from a order by 0", "select *, k from a order by 6",
			"select k + 1 from a order by 2", "select k + 1 as n from a order by n, 2", "select 1 from a order by 1, 2, 3",
			"select a.*, b.* from a join b on b.k = a.k order by 8", "select a.k from a join b on b.k = a.k order by 2",
			"select distinct g from a order by 2", "select distinct * from a order by 5", "select distinct g + 1 from a order by 0",
			"select k from a order by 2 limit 1",
			"select k from a where k = (select k from b order by 2 limit 1)", "select k from a where k = (select k from b order by 2)",
			"select k from a where k = (select k from b order by 0)", "select k from a where k = (select * from one order by 2)",
			"select k from a where exists (select k from b order by 2)", "select k from a where exists (select * from b order by 4)",
			"select exists (select 1 from b order by 2) from a", "select exists (select no from b order by 2) from a",
			"select count(*) from a order by 2", "select count(*) from a order by 0",
			"select g, count(*) from a group by g order by 3", "select g, count(*) from a group by g order by 0",
			"select g, count(*) from a group by g order by 3, count(no)",
			"select k from a order by k, 11", "select k, v from a order by v, k, 3",
		)
	})
}

func TestGroupByName(t *testing.T) {
	t.Run("should group by the result column at the position", func(t *testing.T) {
		checkNamed(t, named(t), false,
			"select g, count(*) from a group by 1 order by 1",
			"select count(*), g from a group by 2 order by 1 desc, 2",
			"select g + 1, count(*) from a group by 1 order by 1",
			"select g + 1 as n, count(*) as c from a group by 1 order by 2 desc, 1",
			"select g + 1 as n, v, sum(r) from a group by 1, 2 order by n, v",
			"select g + 1 as n, v, sum(r) from a group by 2, 1 order by 2, 1 desc",
			"select g + 1, g + 1, count(*) from a group by 1 order by 1",
			"select v as g, count(*) from a group by 1 order by 1",
			"select g, count(*) from a group by 1 having count(*) > 1 order by 1",
			"select g, count(*) from a group by 1 having g > 1 order by 1",
			"select g + 1, count(*) from a group by 1 having g + 1 > 1 order by 1",
			"select g, count(*) from a group by 1 order by 2 desc, 1 limit 2",
			"select a.k as k, h, count(*) from a join b on b.k = a.k group by 1, 2 order by 2, 1",
			"select k from a where g = (select h from b group by 1 order by count(*) desc, 1 limit 1)",
			"select k from a where g = (select h + 0 from b group by 1 order by 1 limit 1)",
			"select g from a group by 1 order by 1",
		)
	})

	t.Run("should group by an alias, and by a column of the table of its name before it", func(t *testing.T) {
		checkNamed(t, named(t), false,
			"select g + 1 as n, count(*) from a group by n order by 1",
			"select g + 1 as n, count(*) from a group by N order by n desc",
			`select g + 1 as n, count(*) from a group by "n" order by "n"`,
			"select g as n, count(*) from a group by n order by n",
			"select lower(v) as n, g + 1 as m, count(*) from a group by m, n order by n, m",
			"select g + 1 as n, g + 1 as n, count(*) from a group by n order by n",
			"select g as n, g + 1 as n, count(*) from a group by n, g + 1 order by 1, 2",
			"select g + 1 as n, count(*) from a group by n having g + 1 > 1 order by n",
			"select g + 1 as n, count(*) + (g + 1) from a group by n order by n",
			"select g + 1 as n, count(*) as c from a group by n order by c desc, n limit 2",
			// The column wins in GROUP BY, and the alias in ORDER BY.
			"select lower(v) as v, count(*) from a group by v order by count(*), min(k)",
			"select g as v, v as g, count(*) from a group by v, g order by v, g",
			"select 0 - g as g, count(*) from a group by g order by count(*), min(k)",
			"select a.g as g, count(*) from a join b on b.k = a.k group by g order by g",
			"select a.g as g, h, count(*) from a join b on b.k = a.k group by g, h order by h, g",
			"select a.k as n, count(*) from a join b on b.k = a.k group by n order by n",
			"select x.g + y.h as n, count(*) from a x join b y on y.k = x.k group by n order by n",
			"select k from a where g = (select h as z from b group by z order by count(*) desc, z limit 1)",
			"select k from a where g = (select h + 0 as z from b group by z order by z limit 1)",
			"select k from a where g = (select h as x from b group by h order by x limit 1)",
			"select g + 1 as n, count(*) from a group by n, k order by k, n",
		)
	})

	t.Run("should give SQLite's error for a position out of range, a missing name, and an aggregate", func(t *testing.T) {
		checkNamed(t, named(t), true,
			"select count(*), g from a group by 3", "select count(*), g from a group by 0", "select count(*), g from a group by -1",
			"select count(*), g from a group by 2, 3", "select count(*), g from a group by 3, 2", "select count(*), g from a group by 65536, no",
			"select count(*), g from a group by no, 0", "select count(*), g from a group by 0, no", "select count(*), g from a group by 3, no",
			"select count(*), g from a group by 3 order by 4", "select count(*), g from a group by 3 order by count(no)",
			"select count(*), g from a group by 1", "select count(*), g from a group by 1, 3", "select count(*), g from a group by 1, no",
			"select count(*) as n from a group by n", "select count(*) as n from a group by n, no", "select count(*) + 1 as n from a group by n",
			"select count(*) from a group by count(*)", "select count(*) from a group by count(no)", "select count(*) from a group by max(k) + 1",
			"select no as n, count(*) from a group by n", "select g as n, count(*) from a where no = 1 group by n",
			"select k from a where g = (select h from b group by 2 order by 1 limit 1)",
			"select count(*) from a group by no order by 5", "select count(*) from a group by no, 9 order by 5", "select count(*) from a group by 9, no order by no",
			"select exists (select k from b), count(*) from a group by 3 order by 1", "select exists (select k from b) as e, count(*) from a group by count(*) order by e",
			"select exists (select no from b) as e, count(*) from a group by 3 order by e",
			"select count(*) as n from a group by max(n)", "select count(*) as n from a group by max(n), no", "select count(*) as n from a group by n, max(n)",
			"select count(*) as n from a group by no, max(n)", "select count(*) as n, 1 as m from a group by m, n", "select count(*) as n, 1 as m from a group by n, m",
			"select count(*) as n, randomblob(4) as m from a group by n, m", "select count(*) as n, g from a group by g, g, n", "select count(*) as n, g from a group by g, g, 1",
			"select count(*) as n, g from a group by g, g, 7",
			"select k from a where exists (select * from b order by no, 1)",
			"select k from a where k = (select sum(g) from b group by 1) order by no", "select k from a where k = (select sum(g) as n from b group by n) order by no",
			"select k from a where k = (select sum(g) + sum(h) from b group by 1) order by no",
			"select k from a where k = (select * from one order by m, 1 limit 1) and no = 1", "select k from a where k = (select distinct * from one order by m, 1 limit 1) order by no",
			"select 1 as n from a where k = (select sum(n) from b group by 1) order by no", "select 1 as n from a where k = (select sum(n) as q from b group by q) order by no",
			"select g as n from a where k = (select sum(n) from b group by 1) order by no", "select 1 as n from a where k = (select sum(n + g) from b group by 1) order by no",
			"select k from a where k = (select sum(h) as n from b group by n + 1) order by no", "delete from a where k = (select sum(h) as n from b group by n + 1) and no = 1",
			"select count(*) as n from a where k = (select max(h) from b group by n + 1) and no = 1", "select count(*) as n from a where k = (select max(h) from b group by h, n) and no = 1",
			"select count(*) as n from a where k = (select max(h) from b group by sum(n)) and no = 1", "select count(*) + 1 as n from a where k = (select max(h) from b group by h, max(n + 1)) and no = 1",
			"select count(k) as n from a where k = (select max(h) from b group by sum(n)) and no = 1",
			"select k from a where k = (select sum(g + h) as g from b group by 1, missing)", "select k from a where k = (select sum(g + h) as g from b group by 1)",
			"select k from a where k = (select sum(g + h) as g from b group by g) and no = 1",
			"select count(*) as m from a where k = (select m as n from b group by max(n)) and no = 1", "select count(*) as m from a where k = (select m + 1 as n from b group by max(n)) and no = 1",
			"select count(*) as m from a where k = (select m + 1 as n from b group by n) and no = 1", "select count(*) as m from a where k = (select m as n from b group by n) and no = 1",
			"select 1 as m from a where k = (select m + 1 as n from b group by max(n)) and no = 1", "select 1 as m from a where k = (select m as n from b group by max(n) + 1) and no = 1",
			"select k as m from a where k = (select m as n from b group by max(n)) and no = 1",
			"select count(*) as m from a where k = (select m as n from b group by n, n) and no = 1",
			"select count(k) as m from a where k = (select m as n from b group by max(n)) and no = 1", "select count(k) as m from a where k = (select m + 1 as n from b group by max(n)) and no = 1",
			"select g as n, count(*) from a group by sum(n)", "select k from a where k = (select x as n from b group by max(n)) and no = 1",
			"select k from a where k = (select x as n from b group by n, max(n)) order by no",
			"select k from a where g = (select max(h) as z from b group by z)", "select k from a where g = (select max(h) from b group by 1)",
		)
	})
}

func TestNameRefusals(t *testing.T) {
	t.Run("should refuse a term with what to write instead, which runs and gives SQLite's answer to the statement", func(t *testing.T) {
		const (
			disguised = "position in %v BY other than a decimal number; write the number alone"
			twice     = "column named twice in %v BY; leave out the later one"
			nested    = "alias in an expression of %v BY; write the expression that it names in its place"
		)
		d := named(t)
		for _, test := range []struct {
			src, what, at string
			// follows is the statement that the message asks for, and answers the one of SQLite that has its
			// answer, or "" for src.
			follows, answers string
		}{
			{"select k, g from a order by (2), 1", fmt.Sprintf(disguised, "ORDER"), "(2)", "select k, g from a order by 2, 1", ""},
			{"select g, count(*) from a group by g, a.g order by g", fmt.Sprintf(twice, "GROUP"), "a.g order", "select g, count(*) from a group by g order by g", ""},
			{"select g, count(*) from a group by g + 1, g, a.g + 1 order by g", fmt.Sprintf(twice, "GROUP"), "a.g + 1", "select g, count(*) from a group by g + 1, g order by g", ""},
			{"select g as h, count(*) from a group by g order by a.g desc, h", fmt.Sprintf(twice, "ORDER"), "h", "select g as h, count(*) from a group by g order by a.g desc", ""},
			{"select a.g as h, count(*) from a group by h order by a.g, h", fmt.Sprintf(twice, "ORDER"), "h", "select a.g as h, count(*) from a group by h order by a.g", ""},
			{"select k, g from a order by +2, k", fmt.Sprintf(disguised, "ORDER"), "+2", "select k, g from a order by 2, k", ""},
			{"select k, g from a order by 0_2, k", fmt.Sprintf(disguised, "ORDER"), "0_2", "select k, g from a order by 2, k", ""},
			{"select g, count(*) from a group by 0_1 order by g", fmt.Sprintf(disguised, "GROUP"), "0_1", "select g, count(*) from a group by 1 order by g", ""},
			{"select exists (select k from b) as e, g + 1 as h, count(*) from a group by h order by h, e", "value in ORDER BY; leave out the term, which orders nothing", "e",
				"select exists (select k from b) as e, g + 1 as h, count(*) from a group by h order by h", ""},
			{"select k, g from a order by 0x2, k", fmt.Sprintf(disguised, "ORDER"), "0x2", "select k, g from a order by 2, k", ""},
			{"select g, count(*) from a group by (1) order by g", fmt.Sprintf(disguised, "GROUP"), "(1)", "select g, count(*) from a group by 1 order by g", ""},
			{"select g, count(*) from a where k = 1 group by 1 + 0", "value in GROUP BY; read the rows of the group in a statement of their own, and compute it in the application", "1 + 0",
				"select g, 1 from a where k = 1", ""},
			{"select g, min(v) from a where k = 1 group by 1 + 0", "value in GROUP BY; read the rows of the group in a statement of their own, and compute it in the application", "1 + 0",
				"select g, v from a where k = 1", ""},
			{"select a.g + 1 as n, count(*) from a join b on b.k = a.k group by n, n order by n", "column named twice in GROUP BY; leave out the later one", "n order", "select a.g + 1 as n, count(*) from a join b on b.k = a.k group by n order by n", ""},
			{"select count(*) from a where k = 1 group by 1 + 0 having g > 1", "value in GROUP BY; read the rows of the group in a statement of their own, and compute it in the application", "1 + 0", "select g, 1 from a where k = 1", "select max(g), count(*) from a where k = 1 group by g having g > 1"},
			{"select 1, count(*) from a group by 1 order by 1 limit 2", "value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING", "1 order",
				"select 1, count(*) from a having count(*) > 0", ""},
			{"select k from a where k = (select count(*) from b group by 1 + 0 order by count(*) limit 1)", "value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING", "1 + 0",
				"select k from a where k = (select count(*) from b having count(*) > 0)", ""},
			{"select count(*) as n from a group by g order by 1, n", fmt.Sprintf(twice, "ORDER"), "n", "select count(*) as n from a group by g order by 1", ""},
			{"select k from a where k = (select * from one order by m, 1 limit 1)", fmt.Sprintf(twice, "ORDER"), "1 limit", "select k from a where k = (select * from one order by m limit 1)", ""},
			{"select k as n, g from a order by n * -1", "expression in ORDER BY; add it, with the expression in place of each alias that is no column, to the select list with an alias that is no column, and order by the alias", "n * -1",
				"select k as n, g, k * -1 as o from a order by o", "select k as n, g, k * -1 as o from a order by k * -1"},
			{"select k, g from a order by 1 + 0, k", "value in ORDER BY; leave out the term, which orders nothing", "1 + 0", "select k, g from a order by k", ""},
			{"select k from a order by 'k', k", "value in ORDER BY; leave out the term, which orders nothing", "'k'", "select k from a order by k", ""},
			{"select g, count(*) from a group by g, 1 + 0 order by g", "value in GROUP BY; leave out the term, which groups nothing", "1 + 0", "select g, count(*) from a group by g order by g", ""},
			{"select 1 as n, g, count(*) from a group by n, g order by g", "value in GROUP BY; leave out the term, which groups nothing", "n, g order", "select 1 as n, g, count(*) from a group by g order by g", ""},
			{"select 5 as n, sum(k) from a where k > 9 group by n", "value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING", "n", "select 5 as n, sum(k) from a where k > 9 having count(*) > 0", ""},
			{"select 5 as n, sum(k) from a group by 1", "value in GROUP BY; leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING", "1", "select 5 as n, sum(k) from a having count(*) > 0", ""},
			{"select 5 as n from a group by n", "value in GROUP BY; add count(*) to the select list, leave out GROUP BY, with any DISTINCT, ORDER BY, and LIMIT above zero, and add count(*) > 0 to HAVING", "n",
				"select 5 as n, count(*) from a having count(*) > 0", "select 5 as n, count(*) from a group by n"},
			{"select k from a where g = (select 2 as n from b group by n) order by k", "value in GROUP BY; read the value in a statement of its own, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", "n)",
				"select k from a where g = 2 order by k", ""},
			{"select a.k, k from a order by a.k, k", fmt.Sprintf(twice, "ORDER"), "k", "select a.k, k from a order by a.k", ""},
			{"select *, g as n from a order by 2, n, k", fmt.Sprintf(twice, "ORDER"), "n, k", "select *, g as n from a order by 2, k", ""},
			{"select k, g from a order by g, 2, k", fmt.Sprintf(twice, "ORDER"), "2, k", "select k, g from a order by g, k", ""},
			{"select g as n, count(*) from a group by g, n order by g", fmt.Sprintf(twice, "GROUP"), "n order", "select g as n, count(*) from a group by g order by g", ""},
			{"select a.g, count(*) from a join b on b.k = a.k group by g, 1 order by g", fmt.Sprintf(twice, "GROUP"), "1 order", "select a.g, count(*) from a join b on b.k = a.k group by g order by g", ""},
			{"select g + 1 as n, count(*) from a group by g + 1, n * 2 order by n", fmt.Sprintf(nested, "GROUP"), "n * 2",
				"select g + 1 as n, count(*) from a group by g + 1, (g + 1) * 2 order by n", ""},
			{"select g + 1 as n, count(*) from a group by g + 1 order by max(n), n", fmt.Sprintf(nested, "ORDER"), "n), n",
				"select g + 1 as n, count(*) from a group by g + 1 order by max(g + 1), n", ""},
			{"select k from a order by k * -1", "expression in ORDER BY; add it to the select list with an alias that is no column, and order by the alias", "k * -1",
				"select k, k * -1 as n from a order by n", "select k, k * -1 as n from a order by k * -1"},
			{"select k from a order by (k) desc", "parentheses in ORDER BY; leave them out", "(k)", "select k from a order by k desc", ""},
			{"select g as n, count(*) from a group by (n) order by g", "parentheses in GROUP BY; leave them out", "(n)", "select g as n, count(*) from a group by n order by g", ""},
			{"select g, count(*) from a group by g order by ((g))", "parentheses in ORDER BY; leave them out", "((g))", "select g, count(*) from a group by g order by g", ""},
			{"select k from a where exists (select h from b order by h + 1) order by k", "expression in ORDER BY; leave out the term, which decides nothing in EXISTS", "h + 1",
				"select k from a where exists (select h from b) order by k", ""},
			{"select k from a order by (select max(h) from b), k", "subquery in ORDER BY; leave out the term, or, if the subquery names a column of the statement, select it with an alias, and order by the alias", "(select", "select k from a order by k", ""},
		} {
			got := d.i.query(test.src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", test.what, strings.LastIndex(test.src, test.at)), got.message, test.src)
			checkNamed(t, d, false, test.follows)
			answers := test.answers
			if answers == "" {
				answers = test.src
			}
			want := d.o.runAsWritten(t, answers)
			is.Equal(t, "", want.err, answers)
			is.EqualSlice(t, want.rows, d.i.query(test.follows).rows, test.src)
		}
	})
}

// TestGroupByName_spellings writes one column with its table, and with an alias of it, and without, in the
// clauses of one statement. SQLite compares what the names stand for.
func TestGroupByName_spellings(t *testing.T) {
	t.Run("should take the two spellings of a column for one grouping term in every clause", func(t *testing.T) {
		checkNamed(t, named(t), false,
			"select a.g, count(*) from a group by g order by a.g",
			"select g, count(*) from a group by a.g order by g desc",
			`select "A"."G", g, a.G, count(*) from a group by G order by a.g`,
			"select a.g from a group by g having a.g > 1 order by a.g",
			"select g from a group by a.g having g is null or max(a.k) > 2 order by a.g",
			"select x.g, count(*) from a x group by g order by x.g",
			"select a.g as h, count(*) from a group by g order by h",
			"select a.g as h, count(*) from a group by h order by a.g",
			"select a.g as h, count(*) from a group by h order by g",
			"select a.g as g, count(*) from a group by g order by a.g",
			"select a.g, count(*) from a group by 1 order by g",
			"select g, count(*) from a group by 1 having a.g > 0 order by 1",
			"select a.g, v, count(*) from a group by a.v, g order by v, a.g",
			"select a.g + 1, count(*) from a group by g + 1 order by a.g + 1",
			"select g + 1, count(*) from a group by a.g + 1 having a.g + 1 > 2 order by g + 1",
			"select (g + 1) * 2, count(*) from a group by a.g + 1 order by a.g + 1",
			"select (g * 2) * 3 as n, (a.g * 2) * 3, max(k) from a group by n, a.g * 2 order by n",
			"select -a.r, count(*) from a group by -r order by -a.r",
			"select a.v || 'x', lower(v), count(*) from a group by v || 'x', lower(a.v) order by lower(v), a.v || 'x'",
			"select case when a.g > 1 then v end, count(*) from a group by case when g > 1 then a.v end order by case when a.g > 1 then a.v end",
			"select a.g in (1, 2), v like 'A', count(*) from a group by g in (1, 2), a.v like 'A' order by a.g in (1, 2), v like 'A'",
			"select coalesce(a.g, 0) + count(*) from a group by coalesce(g, 0) order by coalesce(a.g, 0)",
			"select a.g, max(a.k) from a group by g having a.g <> 1 order by max(k)",
			"select sum(k), sum(a.k), count(distinct v), count(distinct a.v) from a group by a.g order by sum(a.k), g",
			"select min(a.k), v from a group by g, v having min(k) > 0 order by min(a.k)",
			"select distinct a.g from a order by g",
			"select distinct g + 1 from a order by a.g + 1",
		)
	})

	t.Run("should take them for one in joins", func(t *testing.T) {
		checkNamed(t, named(t), false,
			"select a.g, count(*) from a join b on b.k = a.k group by g order by a.g",
			"select g, h, count(*) from a left join b on b.k = a.k group by a.g, b.h order by h, a.g",
			"select y.h, count(*) from a x left join b y on y.k = x.k group by h having y.h is null or h > 0 order by y.h",
			"select x.g + y.h, count(*) from a x join b y on y.k = x.k group by g + h order by x.g + h",
			"select x.g as n, y.x as o, count(*) from a x left join b y on y.k = x.k left join one z on z.m = x.k group by g, o order by n, y.x",
			"select g, z.m, max(x.k) from a x left join b y on y.k = x.k left join one z on z.m = y.k group by x.g, m having m is null or z.m = 1 order by x.g, m",
			"select x.k, y.k, count(*) from b y join a x on x.g = y.h group by x.k, y.k order by y.k, x.k",
		)
	})

	t.Run("should keep the columns of two tables apart, also of one table that is joined with itself", func(t *testing.T) {
		d := named(t)
		for _, src := range []string{
			"select y.g, count(*) from a x join a y on y.k = x.g group by x.g",
			"select x.g, count(*) from a x join a y on y.k = x.g group by y.g",
			"select a.k, count(*) from a join b on b.k = a.k group by b.k",
			"select b.h, count(*) from a join b on b.k = a.k group by g",
			"select count(*) from a x join a y on y.k = x.g group by x.g having y.g > 1",
			"select y.g + 1, count(*) from a x join a y on y.k = x.g group by x.g + 1",
		} {
			got := d.i.queryValues(src, nil)
			is.Equal(t, "not supported", got.err, src)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: column outside GROUP BY"), src+": "+got.message)
		}
		checkNamed(t, d, false,
			"select x.g, y.g, count(*) from a x join a y on y.k = x.g group by x.g, y.g order by y.g, x.g",
			"select x.g, count(*) from a x join a y on y.k = x.g group by x.g order by x.g",
		)
	})

	t.Run("should give SQLite's error for a name that two tables have, or that the named one does not", func(t *testing.T) {
		checkNamed(t, named(t), true,
			"select x.g, count(*) from a x join a y on y.k = x.g group by g",
			"select g, count(*) from a x join a y on y.k = x.g group by x.g",
			"select x.g, count(*) from a x join a y on y.k = x.g group by x.g order by g",
			"select x.g, count(*) from a x join a y on y.k = x.g group by x.g having g > 1",
			"select distinct a.k + 1 from a join b on b.k = a.k order by k + 1",
			"select distinct lower(x.v) from a x join a y on y.k = x.k order by lower(v)",
			"select distinct x.v is null from a x join a y on y.k = x.k order by v is null",
			"select distinct g + 1 from a join b on b.k = a.k order by b.g + 1",
			"select distinct g + 1 from a order by b.g + 1",
			"select distinct g + 1 from a x order by a.g + 1 limit 1",
			"select distinct g, k + 1 from a order by b.g, x.k + 1",
			"select x.g, count(*) from a x join a y on y.k = x.g group by x.g, g",
			"select a.k + 1, count(*) from a join b on b.k = a.k group by k + 1",
			"select a.h, count(*) from a join b on b.k = a.k group by h",
			"select h, count(*) from a join b on b.k = a.k group by a.h",
			"select b.g, count(*) from a group by g",
		)
	})
}

func TestGroupByName_refused(t *testing.T) {
	t.Run("should refuse what is not supported of the groups also where a column wins over the alias", func(t *testing.T) {
		d := named(t)
		for _, test := range []struct{ src, plain string }{
			{"select hex(k), sum(k) as v from a group by v", "select hex(k), sum(k) as w from a group by v"},
			{"select k, sum(k) as v from a group by v order by sum(k)", "select k, sum(k) as w from a group by v order by sum(k)"},
			{"select x.k, x.g as v, count(*) from a as x group by v", "select x.k, x.g as w, count(*) from a as x group by v"},
			{"select k from b where h = (select max(g) as v from a group by v order by r limit 1)", "select k from b where h = (select max(g) as w from a group by v order by r limit 1)"},
		} {
			is.Equal(t, "", d.o.runAsWritten(t, test.src).err)
			want, got := d.i.queryValues(test.plain, nil), d.i.queryValues(test.src, nil)
			is.Equal(t, "not supported", want.err, test.plain)
			is.Equal(t, want.message, got.message, test.src)
		}
	})
}

func TestGroupByName_misused(t *testing.T) {
	t.Run("should not give a later error for a write whose subquery groups by a term with an alias of an aggregate, or by an aggregate of the table of the write", func(t *testing.T) {
		d := named(t)
		for _, src := range []string{
			"delete from a where k = (select sum(h) as n from b group by n + 1) returning no",
			"update a set g = 1 where k = (select count(*) as n from b group by h, n > 1) returning no",
			"delete from a where k = (select sum(h) as n from b group by n + 1) and k = (select * from b)",
			"delete from a where k = (select sum(h) as n from b group by max(g)) returning no",
			"delete from a where k = (select sum(h) as n from b where min(h) > 1 group by n + 1)",
			"delete from a where k = (select sum(h) as n from b group by max(g)) or k = (select * from b)",
			"delete from a where k = (select sum(h) as n from b group by n + 1) and k = (select max(h) from b where max(h) > 1)",
		} {
			is.True(t, strings.HasPrefix(d.o.runAsWritten(t, src).err, "1/1: misuse of aggregate: "), src)
			is.Equal(t, "not supported", d.i.query(src).err, src)
		}
	})
}

func TestGroupByName_twiceWithLiteral(t *testing.T) {
	t.Run("should say to write a literal of a repeated term in one way, since GROUP BY tells two ways apart", func(t *testing.T) {
		const advice = "column named twice in GROUP BY; leave out the later one, and write its literals everywhere as the first one does"
		d := named(t)
		for _, step := range []huntStep{
			{refused: advice, src: "select a.r * 1.0, r * 1.00 from a group by r * 1.0, a.r * 1.00", rewrite: "select a.r * 1.0, r * 1.0 from a group by r * 1.0"},
			{refused: advice, src: "select r * 1.0, r * 1.00 from a join b on b.k = a.k group by r * 1.0, r * 1.00", rewrite: "select r * 1.0, r * 1.0 from a join b on b.k = a.k group by r * 1.0"},
			{refused: advice, src: "select k + 0, a.k + -0 from a group by k + 0, a.k + -0", rewrite: "select k + 0, a.k + 0 from a group by k + 0"},
		} {
			is.Equal(t, "", d.hunt(step, false), step.src)
		}
	})
}

func TestGroupByName_twiceInJoin(t *testing.T) {
	t.Run("should refuse the first term of a join for what it is, and not the second for naming it again", func(t *testing.T) {
		const src = "select randomblob(4) as n, count(*) from a join b on b.k = a.k group by n, n"
		is.Equal(t, fmt.Sprintf("s4ql: not supported: randomblob in GROUP BY; group the rows in the application (at offset %v)", strings.Index(src, "n, n")), named(t).i.query(src).message)
	})
}

func TestNames_limits(t *testing.T) {
	t.Run("should give SQLite's too many terms in GROUP BY clause above 2,000 terms, after the names and before a position out of range", func(t *testing.T) {
		d := named(t)
		const by = "select count(*) from a group by "
		terms := strings.Repeat("9, ", 1999)
		checkNamed(t, d, true, by+terms+"9", by+terms+"9, 9", by+terms+"9, no", by+terms+"g, count(*)", by+terms+"9, 0", by+strings.Repeat("g, ", 2000)+"g", by+strings.Repeat("g, ", 2000)+"no")
	})

	t.Run("should stop at SQLite's largest number of result columns where every * has as many", func(t *testing.T) {
		d := newDuo(t, 0, "create table wide ("+manyColumns(2000)+") strict, without rowid")
		checkNamed(t, d, true, "select "+strings.Repeat("*, ", 1999)+"* from wide order by 1")
	})
}

func TestPositions_parameters(t *testing.T) {
	t.Run("should count the parameter of an expression once that a position names again", func(t *testing.T) {
		d := named(t)
		for _, src := range []string{"select g + ?, count(*) from a group by 1 order by 1", "select g + ? as n, count(*) from a group by n order by n",
			"select count(*) from a group by (g + ?) order by count(*)", "select ? + g, count(*) from a where k > 0 group by 1 having count(*) > 0 order by 2, 1", "select k + ? as n from a order by 1 desc"} {
			want, got := d.o.runAsWritten(t, src, int64(3)), d.i.queryValues(src, values([]any{int64(3)}))
			is.Equal(t, "", want.err, src)
			is.Equal(t, "", got.err, src+": "+got.message)
			is.EqualSlice(t, want.rows, got.rows, src)
		}
	})
}

func TestNameEvent(t *testing.T) {
	t.Run("should log how the rows come for a position and an alias as for the column or the expression", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{"create table t (k int primary key, g int, v text) strict, without rowid", "create index tg on t (g)",
			"insert into t values (1, 2, 'a')", "insert into t values (2, 1, 'b')", "insert into t values (3, 2, 'c')"} {
			is.Equal(t, "", i.exec(src).err)
		}
		for _, test := range []struct{ named, plain, order, spooled string }{
			{"select k, g from t order by 2, 1", "select k, g from t order by g, k", "delivered", ""},
			{"select * from t order by 3, 1", "select * from t order by v, k", "sorted", ""},
			{"select *, g as n from t order by n, k", "select *, g as n from t order by g, k", "delivered", ""},
			{"select g, count(*) from t group by 1 order by 1", "select g, count(*) from t group by g order by g", "delivered", ""},
			{"select g + 1 as n, count(*) from t group by n order by n", "select g + 1 as n, count(*) from t group by g + 1 order by g + 1", "", "3"},
		} {
			event := func(src string) map[string]string {
				// Both draw the same directions.
				i.e.SetSeed(6)
				is.Equal(t, "", i.query(src).err, src)
				ev, _ := h.last(t)
				for _, key := range []string{"duration.total", "statement.sql"} {
					delete(ev, key)
				}
				return ev
			}
			got := event(test.named)
			is.Equal(t, fmt.Sprint(event(test.plain)), fmt.Sprint(got), test.named)
			is.Equal(t, test.order, got["statement.order"], test.named)
			is.Equal(t, test.spooled, got["statement.spool_rows"], test.named)
		}
	})
}

// named gives the select q with its terms resolved in the tables of o, as [stmttest.Named] says.
func (o *oracle) named(t testing.TB, q *stmt.Select) *stmt.Select {
	t.Helper()
	return stmttest.Named(q, stmttest.ColumnsOf(o.joinTables(t, q))...)
}

func TestPair_checkJoinModel_longKey(t *testing.T) {
	t.Run("should sort one table by a text of more than half of the length limit as SQLite does", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), nil)
		p.joins = true
		for _, src := range []string{"create table t (k int primary key, g int, s text) strict, without rowid", "insert into t values (1, 1, 'y')", "insert into t values (2, 1, '" + strings.Repeat("x", 640) + "')", "insert into t values (3, 2, 'a')"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}))
		}
		for _, src := range []string{"select * from t order by 3 desc, 1", "select g as h, *, k as n from t order by 4 desc", "select * from t where g + k > 2 order by s desc, k limit 1"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}))
			is.Equal(t, "", p.last.err)
		}
	})

	t.Run("should take the rows of a sorted join with IN of a subquery, whose record SQLite refuses for its length, as SQLite gives them without the limit", func(t *testing.T) {
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, 1000), nil)
		p.of(stmttest.InSubquery)
		for _, src := range []string{"create table t (k int primary key, g int, s text) strict, without rowid", "create index t_g on t (g, k)", "insert into t values (1, 1, 'y')", "insert into t values (2, 1, '" + strings.Repeat("x", 640) + "')"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}))
		}
		src := "select * from t as x left join t as y on y.g = 1 where x.k in (select k from t) order by x.k, y.k"
		is.Equal(t, tooBig, p.o.run(t, src).err)
		is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}))
		is.Equal(t, 4, len(p.last.rows))
	})
}

func TestReachOrder(t *testing.T) {
	t.Run("should take the name of an alias after a * for the column of the * that has it", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), nil)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table t (k int primary key, g int) strict, without rowid"}))
		for _, src := range []string{"select *, -g as k from t order by g, k", "select g + 1 as k, * from t order by g, k", "select *, -g as k from t order by k"} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			table, columns := p.o.columns(t, "t")
			chosen := 0
			reachOrder(t, p.o, s.(*stmt.Select), stmttest.Call{Src: src, Query: true}, p.i.query(src), "ok", table, columns, func(kind string) {
				if strings.HasPrefix(kind, "chosen") {
					chosen++
				}
			})
			is.True(t, chosen > 0, src)
		}
	})
}

// ordersStar reports whether s is a select of one table with a * and an ORDER BY, of which only the table
// tells what a term stands for.
func ordersStar(s stmt.Statement) bool {
	q, ok := s.(*stmt.Select)
	return ok && !joins(s) && q.OrderBy != nil && q.Columns == nil && (q.Results == nil || slices.ContainsFunc(q.Results, func(r stmt.ResultColumn) bool { return r.Star }))
}

// nestedNames is a database whose tables share the names k, a, n, and b, so that a bare name in a subquery over
// a join is most often one of both its tables and of the statement.
func nestedNames(t *testing.T) *duo {
	t.Helper()
	return newDuo(t, 0,
		"create table t (k int primary key, a int, n int) strict, without rowid",
		"create table u (k int primary key, a int, b int) strict, without rowid",
		"create table v (k int primary key, b int, n int) strict, without rowid",
		"create index ta on t (a)", "create index vb on v (b)",
		"insert into t values (1, null, 1), (2, 3, 1), (3, 3, null)",
		"insert into u values (1, 7, 1), (2, 8, 2)",
		"insert into v values (1, 1, 1), (2, 2, null), (5, 1, 3)")
}

// checkWriteFails requires SQLite's error of each write, which fails, with its offset, and the tables as before.
func checkWriteFails(t *testing.T, d *duo, writes ...string) {
	t.Helper()
	before := d.same()
	for _, src := range writes {
		want := d.o.runAsWritten(t, src)
		is.True(t, want.err != "", src)
		got := d.i.exec(src)
		is.Equal(t, fmt.Sprint(want.err, " at ", want.offset), fmt.Sprint(got.err, " at ", got.offset), src+": "+got.message)
		is.Equal(t, before, d.same(), src)
	}
}

func TestNames_ambiguousInside(t *testing.T) {
	t.Run("should give SQLite's error for a bare name that two tables of a subquery of IN have, also where the subquery names the column of the statement with its table", func(t *testing.T) {
		const both = "select x.k from u x join u y on y.k = x.k where a is null and t.a is null"
		d := nestedNames(t)
		checkNamed(t, d, true,
			"select k from t where k in ("+both+")",
			"select k from t where k not in ("+both+")",
			"select k from t where k = 1 or k in ("+both+")",
			"select k from t where k in (select x.k from u x join u y on y.k = x.k and a = t.a)",
			"select k from t where k in (select a from u x join u y on y.k = x.k where x.a = t.a)",
			"select k from t where k in (select x.k from u x join u y on y.k = x.k where x.a = t.a order by a limit 1)",
			"select k from t where k in (select x.k from u x join u y on y.k = x.k where x.a = t.a group by x.k having max(a) > 1)",
			"select t.k from t join v on v.k = t.k and t.k in ("+both+")",
			"select t.k from t left join v on v.k in ("+both+")",
			"select a, count(*) from t group by a having a in (select x.k from u x join u y on y.k = x.k where a = 1)",
		)
		checkWriteFails(t, d,
			"delete from t where k in ("+both+")",
			"delete from t where k not in ("+both+") returning k",
			"update t set a = 5 where k in ("+both+")",
			"update t set a = 5 where n = 1 or k in ("+both+")",
		)
	})

	t.Run("should take the column of the statement where the subquery has the name in no table, and give its rows", func(t *testing.T) {
		d := nestedNames(t)
		for _, src := range []string{
			"select k from t where k in (select x.k from v x join v y on y.k = x.k where a is null and t.a is null)",
			"select k from t where k in (select x.k from v x join v y on y.k = x.k where a = 3 and t.a = 3)",
		} {
			d.draws(false, src)
		}
		d.run("update t set a = 5 where k in (select x.k from v x join v y on y.k = x.k where a = 3 and t.a = 3)").ok()
		d.run("delete from t where k in (select x.k from v x join v y on y.k = x.k where a = 5 and t.a = 5)").ok()
		d.same()
	})

	t.Run("should number the terms of ORDER BY as the text does, where no name in the subquery is of one column", func(t *testing.T) {
		checkNamed(t, nestedNames(t), true,
			"select k from v where k in (select 1 from t x join t x on 1 = 1 order by v.b, 2)",
			"select k from v where k in (select 1 from t x join t x on 1 = 1 order by v.b, v.n, a)",
			"select k from v where k in (select 1 from t x join u x on 1 = 1 order by v.b, 2)",
		)
	})

	t.Run("should refuse a subquery with an aggregate of the statement before any later error, or give the error of SQLite", func(t *testing.T) {
		d := nestedNames(t)
		// SQLite takes the subquery for one without the aggregate, and its errors come in the order of that.
		for _, src := range []string{
			"select k from v where v.k in (select max(v.b) from t join u on u.k = t.k where a = 1) and no1 = 1",
			"select k from v where v.k in (select count(v.b) from t where no2 = 1) and no1 = 1",
			"select k from v where v.k in (select k from t group by k + sum(v.b)) and no1 = 1",
			"select k from v where v.k in (select max(v.b) from t group by k having count(no2) > 1) and no1 = 1",
			"select k from v where v.k in (select max(v.b) from t having count(no1) > 0)",
			"select k from v where v.k in (select max(v.b) from t where no1 = 1 having 1 = 1)",
			"select k from v where v.k in (select 1 from t having max(v.b) > 1) and no1 = 1",
			"select k from v where v.k in (select max(v.b) from t where count(k) > 0 and no1 = 1)",
			"select k from v where v.k in (select max(v.b) from t where count(v.b) > 0) and no1 = 1",
			"select (select max(v.b) from t having count(no1) > 0) from v",
			"select k from v where v.k in (select max(v.b) + max(k) from t having count(no1) > 0)",
			"select k from v where v.k in (select v.b as z from t group by max(z)) and no1 = 1",
			"select k from v where v.k in (select v.b as z from t group by max(z), count(k)) and no1 = 1",
			"select v.b as z from v where v.k = (select max(z) from t having 1 = 1)",
			"select 1 as z from v where v.k = (select max(z + v.b) from t having 1 = 1)",
			"select 1 as z from v where v.k in (select max(z + v.b) from t having 1 = 1)",
			"select 1 as z from v where v.k in (select max(z) from t having max(k) > 1)",
			"select 1 as z from v where v.k in (select max(z) from t)",
			"select 1 as z from v where v.k in (select max(z) from t having count(no1) > 0)",
			"select 1 as z from v where v.k = (select max(z) from t where no1 = 1 having 1 = 1)",
			"select k from v where v.k in (select max(max(v.b)) from t) and no1 = 1",
			"select k from v where v.k in (select max(k + max(v.b)) from t) and no1 = 1",
			"select k from v where v.k in (select max(v.b + max(k)) from t) and no1 = 1",
			"select k from v where v.k in (select k from t group by k having max(k + max(v.b)) > 1) and no1 = 1",
			"select k from v where v.k in (select min(max(v.b)) from t having 1 = 1)",
			"select count(*) as z from v where k in (select count(*) from t group by z) and no1 = 1",
			"select count(*) as z from v where k in (select count(*) from t where no2 = 1 group by z) and no1 = 1",
			"select k + 1 as z from v where k in (select case when count(z) > 1 then k else 1 end as z from u group by z) and no1 = 1",
			"select k from v where v.k in (select count(distinct v.b, v.k) from t having 1 = 1)",
			"select 1 as z from v where v.k = (select max(z) from t having count(*) > 1)",
			"select count(*) as z from v where v.k = (select max(z) from t having 1 = 1)",
			"select count(*) as b from v where k in (select t.k from t group by t.k, b)",
			"select count(*) as b from v where k in (select count(*) from t group by b)",
			"select count(*) as b from v where k in (select count(*) from t group by b) and no1 = 1",
			"select exists (select 1 from t where t.k = v.k) as z from v where v.k in (select max(z) from t having count(no1) > 0)",
			"select exists (select 1 from u where u.k = v.b) as z from v where v.k = (select max(z) from t having count(no1) > 0)",
			"select (select v.b from t limit 1) as z from v where v.k in (select max(z) from t having count(no1) > 0)",
			"select 1 as z from v where k in (select max(z) as z from t having min(z) > 1) and no1 = 1",
			"select count(*) over () as z from v where k in (select max(z) from t group by max(z))",
			"select count(*) as z from v where k in (select max(z) from t)",
		} {
			d.run(src)
		}
		for _, src := range []string{
			"select k from v where v.k in (select max(v.b) from t having count(no1) > 0)",
			"select k from v where v.k in (select max(max(v.b)) from t) and no1 = 1",
			"select 1 as z from v where v.k in (select max(z) from t having max(k) > 1)",
		} {
			is.True(t, strings.HasPrefix(d.run(src).got.message, "s4ql: not supported: aggregate of columns outside a subquery alone, "), src)
		}
		for _, src := range []string{
			"select count(*) as z from v where k in (select max(z) from t)",
			"select count(*) as z from v having count(*) in (select z from u)",
			"select count(*) over () as z from v where k in (select z from t)",
		} {
			is.True(t, strings.HasPrefix(d.run(src).got.message, "s4ql: not supported: alias of an aggregate or a window function of the select list in a subquery; select it in a statement of its own, and compute the rest in the application"), src)
		}
		d.run("select count(*) from v").ok()
		d.run("select count(*) over () from v").ok()
		// The aggregate in a statement of its own, as the other message says.
		d.run("select max(b) from v").ok()
		d.run("select k from v where v.k in (select ? from t)", 3).ok()
	})

	t.Run("should give SQLite's error for such a name in the subquery after a name that is missing in a test for NULL", func(t *testing.T) {
		checkNamed(t, nestedNames(t), true,
			"select k from v where no1 is null and v.k in (select n from v join t as y on y.k = v.k)",
			"select k from v where excluded.a is null and v.k in (select abs(n) from v join t as y on y.k = v.k)",
			"select v.b from v join u as x on x.k = v.k where b is null and v.n in (select n from v join t as y on v.b >= 1 group by n having max(x.a) > 1)",
			"select k from v where no1 is null and v.k in (select y.k from v join t as y on y.k = v.k where n = 1)",
		)
	})
}

func TestNames_columnOfStatementAfterMissing(t *testing.T) {
	t.Run("should go on after a column of the statement in a subquery of IN, as after one of its own, and stop at a value, after a missing name in a test for NULL", func(t *testing.T) {
		d := nestedNames(t)
		checkNamed(t, d, true,
			"select k from v where b not in (select case when no1 is null then v.b else no2 end from t)",
			"select k from v where b not in (select case when no1 is null then 1 else no2 end from t)",
			"select k from v where b in (select t.k from t where abs(no1) = v.b and no2 is null)",
			"select k from v where b in (select t.k from t where abs(no1) = 1 and no2 is null)",
			"select k from v where b in (select t.k from t where abs(no1) in (v.b, no2))",
			"select k from v where b in (select t.k from t where abs(no1) in (1, no2))",
		)
		checkWriteFails(t, d, "delete from v where b not in (select case when no1 is null then v.b else no2 end from t)")
	})

	t.Run("should go on after a column of the statement in LIKE, as the sole element of IN, and in the terms of GROUP BY and ORDER BY, and stop at a value there", func(t *testing.T) {
		checkNamed(t, nestedNames(t), true,
			"select k from v where b in (select t.k from t where no1 is null and no2 like v.b)",
			"select k from v where b in (select t.k from t where no1 is null and no2 like 'a')",
			"select k from v where b in (select t.k from t where no1 is null and v.b like no2)",
			"select k from v where b in (select t.k from t where abs(no1) in (abs(v.b)) and no2 is null)",
			"select k from v where b in (select t.k from t where abs(no1) in (abs(1)) and no2 is null)",
			"select k from v where b in (select t.k from t where abs(no1) in (v.b) and no2 is null)",
			"select k from v where b in (select case when abs(no1) in (v.b) then no2 else 1 end from t)",
			"select k from v where b in (select case when abs(no1) in (1) then no2 else 1 end from t)",
			"select k from v where b in (select max(t.k) from t group by coalesce(abs(no1), v.b, no2))",
			"select k from v where b in (select max(t.k) from t group by coalesce(abs(no1), 1, no2))",
			"select k from v where b in (select max(t.k) from t group by t.k order by max(coalesce(abs(no1), v.b, no2)), t.k limit 1)",
			"select k from v where b in (select max(t.k) from t group by t.k order by max(coalesce(abs(no1), 1, no2)), t.k limit 1)",
			"select (select max(t.k) from t group by coalesce(abs(no1), v.b, no2) limit 1) from v",
		)
	})

	t.Run("should stop at an OR in parentheses beside a column of the statement, after a missing name in a test for NULL", func(t *testing.T) {
		checkNamed(t, nestedNames(t), true,
			"select k from v where b in (select t.k from t where (no1 is null or (no2 is null or v.b = t.k)))",
			"select k from v where b in (select t.k from t where (no1 is null or (v.b is null or no2 is null)))",
			"select k from v where b in (select t.k from t where (no1 is null or no2 is null or v.b = t.k))",
		)
	})
}

func TestNames_refusedSubquery(t *testing.T) {
	t.Run("should give SQLite's error of a name in a subquery of IN before the refusal of a term outside it, and before a name after it", func(t *testing.T) {
		d := nestedNames(t)
		checkNamed(t, d, true,
			"select k from v where v.k in (select t.k from t join u on u.k = t.k where no2 = 1 order by v.k limit 1)",
			"select k from v where v.k in (select t.k from t join u on u.k = t.k order by v.k, a limit 1)",
			"select k from v where v.k in (select t.k from t join u on u.k = t.k order by a, v.k limit 1)",
			"select k from v where v.k in (select t.k from t join u on u.k = t.k where 2 > a order by v.k, a limit 1) and no1 = 1",
			"select k from v where v.k in (select count(*) from t join u on u.k = t.k where 2 > a group by v.b)",
			"select k from v where v.k in (select count(*) from t join u on u.k = t.k where v.b = 1 group by a)",
			"select k from v where v.k in (select count(*) from t join u on u.k = t.k group by v.b, no2)",
			"select k from v where v.k in (select t.k from t where v.b = 1 order by no2)",
			"select k from v where v.k in (select t.k from t where v.b = 1 group by t.k having max(no2) > 1)",
			"select k from v where v.k in (select count(no2) from t where v.b = 1)",
		)
		checkWriteFails(t, d, "delete from v where k in (select t.k from t join u on u.k = t.k where 2 > a order by v.k limit 1)")
		for src, what := range map[string]string{
			"select k from v where v.k in (select t.k from t join u on u.k = t.k order by v.k, t.k limit 1)": "column outside a subquery in its ORDER BY; leave it out, as it orders nothing",
			"select k from v where v.k in (select count(*) from t join u on u.k = t.k group by v.b)":         "column outside a subquery in its GROUP BY; ",
		} {
			is.True(t, strings.Contains(d.i.query(src).message, "s4ql: not supported: "+what), src)
		}
	})
}

func TestNames_notExistsAfterMissing(t *testing.T) {
	t.Run("should stop at NOT before EXISTS after a missing name in a test for NULL, and go on into EXISTS", func(t *testing.T) {
		d := nestedNames(t)
		checkNamed(t, d, true,
			"select k from t where no1 is null and not exists (select no2 from u)",
			"select k from t where no1 is null and exists (select no2 from u)",
			"select k from t where no1 is null and not exists (select 1 from u where no2 = 1)",
			"select k from t where (no1 is null or not exists (select no2 from u))",
			"select t.k from t join u on no1 is null and not exists (select no2 from v) and u.k = t.k",
		)
		checkWriteFails(t, d, "delete from t where no1 is null and not exists (select no2 from u)", "update t set a = 1 where no1 is null and not exists (select no2 from u)")
	})
}

func TestNames_termsOfTwoTables(t *testing.T) {
	t.Run("should not take a term of a subquery for another that names a column of the statement in the place of one of its own", func(t *testing.T) {
		d := nestedNames(t)
		for _, src := range []string{
			"select k from t where k in (select distinct 2 * t.k - k from u order by 2 * k - k limit 1)",
			"select k from t where k in (select distinct 2 * k - k from u order by 2 * t.k - k limit 1)",
			"select k from t where k in (select max(k) from u group by 2 * t.k - k order by 2 * k - k limit 1)",
			"select k from t where k in (select 2 * k - k from u group by 2 * t.k - k limit 1)",
			"select k from t where k in (select 2 * t.k - k from u group by 2 * k - k order by 2 * k - k limit 1)",
			"select k from t where k in (select max(k) from u group by b having 2 * t.k - k > 1)",
			"select (select max(k) from u group by 2 * t.k - k order by 2 * k - k limit 1) from t",
			"select k from v as x where b in (select 2 * b - b from t as x join u as y on y.k = x.k group by 2 * x.b - b order by 2 * b - b limit 1)",
		} {
			d.run(src)
		}
	})

	t.Run("should refuse a table in the subquery with the name of one outside it where only the latter has the column, and run it with another alias", func(t *testing.T) {
		d := nestedNames(t)
		const src = "select k from v as x where b in (select distinct 2 * x.b - b from t as x join u as y on y.k = x.k order by 2 * x.b - b limit 1)"
		is.Equal(t, "s4ql: not supported: column of a table outside a subquery that has the name of a table in it, beside a column in the subquery of the same name; give the table in the subquery another alias (at offset 53)", d.run(src).got.message)
		d.run(strings.NewReplacer("t as x", "t as z", "= x.k", "= z.k").Replace(src)).ok()
		d.run(strings.Replace(src, "order by 2 * x.b", "order by 2 * b", 1))
		// Without DISTINCT, an ORDER BY, and an aggregate, no term is compared with another.
		d.run("select k from v as x where b in (select x.b + b - b from t as x join u as y on y.k = x.k)").ok()
	})

	t.Run("should say what to order by where two terms differ, without a LIMIT and with one", func(t *testing.T) {
		d := nestedNames(t)
		for src, tc := range map[string]struct{ message, rewrite string }{
			"select (select max(k) from u group by 2 * t.k - k order by 2 * k - k limit 1) from t":              {"; if not, order by min() or max() of the term, which can have several values in a group, and then by the GROUP BY terms", "select (select max(k) from u group by 2 * t.k - k order by min(2 * k - k), 2 * t.k - k limit 1) from t"},
			"select k from t where k in (select max(k) from u group by 2 * t.k - k order by 2 * k - k limit 1)": {"; if not, order by min() or max() of the term, which can have several values in a group, and then by the GROUP BY terms", "select k from t where k in (select max(k) from u group by 2 * t.k - k order by min(2 * k - k), 2 * t.k - k limit 1)"},
			"select k from t where k in (select max(k) from u group by 2 * t.k - k order by 2 * k - k)":         {"GROUP BY column; leave out ORDER BY, which decides nothing in a subquery without LIMIT", "select k from t where k in (select max(k) from u group by 2 * t.k - k)"},
			"select k from v where k in (select max(k) from u group by v.k = k order by k = k limit 1)":         {"as in t.c; if not, read the rows in a statement of its own without GROUP BY, and choose the group in the application", ""},
			"select k from t where k in (select max(k) from u group by k order by t.a)":                         {"GROUP BY column; leave out ORDER BY, which decides nothing in a subquery without LIMIT", "select k from t where k in (select max(k) from u group by k)"},
			"select k from t where k in (select count(*) from u group by k order by t.k limit 1)":               {"; leave out the term, which has one value for all groups, and end the ORDER BY with the GROUP BY terms that it does not have", "select k from t where k in (select count(*) from u group by k order by k limit 1)"},
			"select k from t where k in (select max(k) from u group by k order by t.k, max(k) desc limit 1)":    {"; leave out the term, which has one value for all groups, and end the ORDER BY with the GROUP BY terms that it does not have", "select k from t where k in (select max(k) from u group by k order by max(k) desc, k limit 1)"},
			"select k from t where k in (select max(k) from u group by k order by t.a, max(k) desc limit 1)":    {"; leave out the term, which has one value for all groups, and end the ORDER BY with the GROUP BY terms that it does not have", "select k from t where k in (select max(k) from u group by k order by max(k) desc, k limit 1)"},
		} {
			is.True(t, strings.Contains(d.run(src).got.message, tc.message), src)
			if tc.rewrite == "" {
				continue
			}
			d.run(tc.rewrite).ok()
			// The rewrite gives the rows that SQLite gives for the refused statement.
			original := d.o.run(t, src)
			is.Equal(t, "", original.err, src)
			is.EqualSlice(t, original.rows, d.o.run(t, tc.rewrite).rows, src)
		}
		d.run("select k, k = k from u").ok()
		// A term that is new for each group has no such advice.
		for _, src := range []string{
			"select k from t group by k order by hex(randomblob(4)) limit 1",
			"select k from t where k in (select max(k) from u group by k order by coalesce(cast(t.a as text), hex(randomblob(4))) limit 1)",
		} {
			is.True(t, strings.HasPrefix(d.run(src).got.message, "s4ql: not supported: ORDER BY other than a GROUP BY column (at offset "), src)
		}
	})

	t.Run("should refuse a min or max that differs from another in the table of a column alone, as one of them decides the row of the group", func(t *testing.T) {
		d := newDuo(t, 0, "create table o(k int primary key, b int) strict, without rowid", "create table t(k int primary key, v int) strict, without rowid", "insert into o values (1, 10)", "insert into t values (1, -1), (2, 1)")
		const src = "select (select (v * 0.0) * 2 from t group by v * 0.0 having max(o.b + k) > 0 and min(k) > 0 and max(b + k) > 0) from o"
		is.True(t, strings.HasPrefix(d.run(src).got.message, "s4ql: not supported: min or max of a column written with its table and of one without, in a subquery with GROUP BY; write each column with its table before it, as in t.c"))
		d.run(strings.Replace(src, "max(b + k)", "max(o.b + k)", 1)).ok()
		// The names of the GROUP BY decide the refusal on the columns of the tables.
		d = nestedNames(t)
		const aliased = "select k from v where k in (select k + 1 as a from t group by a, k + 1 having max(v.b + k) > 0 and max(b + k) > 0)"
		is.True(t, strings.HasPrefix(d.run(aliased).got.message, "s4ql: not supported: min or max of a column written with its table and of one without, "))
		d.run(strings.Replace(aliased, "max(b + k)", "max(v.b + k)", 1)).ok()
	})

	t.Run("should say to write the table in both terms where one column outside the subquery is written in two ways", func(t *testing.T) {
		d := nestedNames(t)
		for src, message := range map[string]string{
			"select k from v where b in (select count(*) from t group by v.b + k order by b + k limit 1)":         "ORDER BY other than a GROUP BY column; if the two terms name the same columns, write each in both with its table before it, as in t.c; if not, order by min() or max() of the term, which can have several values in a group, and then by the GROUP BY terms",
			"select k from v where k in (select distinct 2 * v.b - k from t order by 2 * b - k limit 1)":          "ORDER BY outside the list of SELECT DISTINCT; if the two terms name the same columns, write each in both with its table before it, as in t.c",
			"select k from v where k in (select distinct 2 * b - t.k from t order by 2 * v.b - t.k desc limit 1)": "ORDER BY outside the list of SELECT DISTINCT; if the two terms name the same columns, write each in both with its table before it, as in t.c",
		} {
			is.True(t, strings.HasPrefix(d.run(src).got.message, "s4ql: not supported: "+message), src)
			d.run(strings.NewReplacer("+ k ", "+ t.k ", "- k ", "- t.k ", " b + ", " v.b + ", "* b ", "* v.b ").Replace(src)).ok()
		}
	})

	t.Run("should take a term that names every column as another does, or its own columns without their table", func(t *testing.T) {
		d := nestedNames(t)
		for _, src := range []string{
			"select k from t where k in (select distinct 2 * t.k - k from u order by 2 * t.k - k limit 1)",
			"select k from t where k in (select distinct 2 * t.k - k from u order by 2 * t.k - u.k limit 1)",
			"select k from t where k in (select distinct 2 * t.k - x.k from u as x order by 2 * t.k - k limit 1)",
			"select k from t where k in (select max(k) from u group by 2 * t.k - u.k order by 2 * t.k - k limit 1)",
		} {
			is.Equal(t, "", d.run(src).got.err, src)
		}
	})
}
