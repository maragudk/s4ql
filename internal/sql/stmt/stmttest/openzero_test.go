package stmttest_test

import (
	"fmt"
	"math"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestOpenZeros_Judge(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	for _, src := range append(stmttest.OpenZeroPragmas(false),
		"create table t (k int primary key, r real not null, s int not null, g text not null) strict, without rowid",
		"insert into t values (1, 0.0, 1, 'a'), (2, 0.0, -1, 'a'), (3, 1.5, 2, 'a'), (4, 0.0, 1, 'b')",
		"create table u (k int primary key, v real, i int) strict, without rowid",
		"create table raise (k int primary key, v real) strict, without rowid", "insert into raise values (1, 0.0), (2, 0.0)") {
		is.NotError(t, c.Exec(src))
	}
	columns := func(table string) []stmttest.TableColumn {
		return map[string][]stmttest.TableColumn{
			"t":     {{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "r", Type: "REAL"}, {Name: "s", Type: "INT"}, {Name: "g", Type: "TEXT"}},
			"u":     {{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: "REAL", Nullable: true}, {Name: "i", Type: "INT", Nullable: true}},
			"raise": {{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: "REAL", Nullable: true}},
		}[table]
	}
	judge := func(t *testing.T, src string, args ...any) stmttest.ZeroOrder {
		t.Helper()
		z, ok := stmttest.OpenZerosOf(src, args, columns)
		if !ok {
			return stmttest.ZeroOrder{}
		}
		return z.Judge(60, "0", "-0", func(text string, optional bool) ([][]string, bool) {
			s, _, err := c.PrepareFirst(text)
			if err != nil {
				is.True(t, optional, fmt.Sprint(err, ": ", text))
				return nil, false
			}
			defer func() { _ = s.Finalize() }()
			for i, a := range args {
				is.NotError(t, s.BindDouble(i+1, a.(float64)))
			}
			var rows [][]string
			for {
				ok, err := s.Step()
				if err != nil || !ok {
					return rows, err == nil
				}
				var row []string
				for i := range s.ColumnCount() {
					if s.ColumnType(i) == sqlite.TypeFloat {
						row = append(row, fmt.Sprint(s.ColumnDouble(i)))
					} else {
						row = append(row, s.ColumnText(i))
					}
				}
				rows = append(rows, row)
			}
		})
	}

	t.Run("should find a zero whose sign the order of the rows decides", func(t *testing.T) {
		for _, src := range []string{
			"select distinct r * s from t",
			"select min(r * s) from t",
			"select g, max(r * s) from t where r = 0.0 group by g",
			"select r * s as z, count(*) from t group by z",
			"select r * s as z from t order by z",
			"select y.*, x.r * x.s as z, 0 * row_number() over (order by y.k, x.k) as n from t as x join raise as y on y.k > 0 order by y.k, z",
			"select r * s as z from t order by z limit 1",
			"select r * s from t union select 9.0",
			"select k, (select min(r * s) from t where g = 'a') from t",
			"with x as (select min(r * s) as m from t) select m from x",
			// The names of the tables of the arms in the ORDER BY around them.
			"select t.k, r * s from t union all select k, v * -1.0 from raise order by t.k",
			"select g, r * s from t union all select 'a', 0.0 order by t.g, 2",
			// The rows of an earlier arm come first in SQLite where they tie.
			"select g, r * s as z from t union select 'c', 1.0 union all select g, -(r * s) from t order by \"g\", \"z\"",
			"select k as a, r * s as b from t where k = 2 union select 9, 1.0 union all select 2, 0.0 as c order by a, c",
			"select k * 1.0 from t union select k * -0.0 from t union all select * from (select distinct 9.0 as n union select k * 0.0 from t) order by n",
			"select k as x, r * s as y from t where k = 2 union select 9, 1.0 union all select * from raise order by x, v",
			// The statements that store it.
			"insert into u select 1, min(r * s), 1 from t",
			"with x as (select min(r * s) as m from t) insert into u (v, k) select m, 1 from x",
			"update raise set v = (select min(r * s) from t)",
			"with x as (select min(r * s) as m from t) update raise set v = (select m from x)",
			// SQLite gives the groups in their order where they tie, and the rows of a window in that of the window.
			"select min(r * s) as z from t where r = 0.0 group by k order by z limit 1",
			"select min(r * s) from t where r = 0.0 group by k order by 1",
			"select z from (select min(r * s) as z from t where r = 0.0 group by k order by z limit 1) as q",
			// A term of the ORDER BY that is no result.
			"select r * s as z, 1 from t where r = 0.0 group by k, g, z order by t.g, 1",
			"select z from (select r * s as z from t where r = 0.0 group by k, g, z order by g, z limit 1) as q",
			"select min(r * s) from t where r = 0.0 group by k, g order by g || max(g), 1 limit 1",
			"select r * s as z, row_number() over (partition by k order by k) as n from t where r = 0.0 order by z, n",
		} {
			t.Run(src, func(t *testing.T) { is.True(t, judge(t, src).Due) })
		}
	})

	t.Run("should find none where no order shows another sign", func(t *testing.T) {
		for _, src := range []string{
			"select distinct r from t",
			"select distinct r * s + 0.0 from t",
			"select k, r * s from t order by k",
			"select k, min(r * s) as z from t group by k order by z, k",
			"select g, max(r * s) from t where k <> 2 group by g",
			"select r * s as z from t group by k, z order by k, z",
			"select r * s as z from t where s = 1 group by k, g, z order by g, z",
			"select count(*) from t group by r * s",
			"select r * s = 0.0 from t order by r * s",
			"select r * s as z from t order by z, s",
			// Each term of the ORDER BY names a column of its own arm.
			"select z from (select k, s, r * s as z from t as x where k = 1 union all select 1, k, r * s from t as y where k = 2 order by x.k, y.k, 3 limit 1) order by z",
			"insert into u select 1, 0.5, min(r * s) = 0.0 from t",
			"insert into u values (1, -0.0, 1)",
			"delete from t where r * s = 0.0",
			// It writes no row.
			"update u set v = (select min(r * s) from t)",
		} {
			t.Run(src, func(t *testing.T) { is.Equal(t, stmttest.ZeroOrder{}, judge(t, src)) })
		}
	})

	t.Run("should find a zero that an argument brings, and none without it", func(t *testing.T) {
		const src = "select min(coalesce(nullif(r, r), iif(k = 1, 0.0, ?))) from t where r = 0.0"
		is.True(t, judge(t, src, math.Copysign(0, -1)).Due)
		is.True(t, !judge(t, src, 0.0).Due)
	})

	t.Run("should not tell of an ON CONFLICT whose rows differ in the sign of a zero", func(t *testing.T) {
		got := judge(t, "insert into u select 1, r * s, 1 from t where r = 0.0 order by r * s on conflict (k) do nothing")
		is.True(t, got.Unsure)
	})

	t.Run("should not tell of a DO UPDATE whose subquery has such a zero", func(t *testing.T) {
		got := judge(t, "insert into u select 1, 0.5, 1 from t where true on conflict (k) do update set v = (select min(r * s) from t)")
		is.Equal(t, stmttest.ZeroOrder{Unsure: true}, got)
	})
}
