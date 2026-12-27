package engine_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestEngine_compound(t *testing.T) {
	t.Run("should give the rows of SQLite", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"select k from p union all select p from c",
			"select k from p union select p from c",
			"select k, a from p union all select k, a from p",
			"select k, a from p union select k, a from p",
			"select a from p union select p from c union all select a from p",
			"select a from p union all select p from c union select a from p",
			"select a from p union select p from c union all select 9 union select 10 union all select 1 union all select 1",
			"select * from p union all select * from p",
			"select * from p union select * from p",
			"select 1 union all select 1",
			"select 1 union select 1",
			"select null union select null",
			"select null, 1 union all select 'a', null union select 'a', 1",
			"select a, null as p from p union all select null, p from c",
			"select a, null as p from p union select null, p from c",
			"select k as n, 'p' as kind from p union all select k, 'c' from c order by n, kind",
			"select k as n, 'p' as kind from p union all select k, 'c' from c order by kind desc, 1 limit 9",
			"select k as n, 'p' as kind from p union select k, 'c' from c order by kind desc, 1 limit 9",
			"select count(*) as n, a from p group by a union all select count(*), p from c group by p order by n, a",
			"select count(*) as n, a from p group by a union select count(*), p from c group by p order by n desc, a desc limit 3",
			"select distinct a from p union all select distinct p from c order by a",
			"select p.k, c.v from p join c on c.p = p.k union all select p.k, c.v from p left join c on c.p = p.k order by p.k, v",
			"select k from p where a in (select p from c) union all select k from c where v like 'X' order by k",
			"select k from p where a = (select n from one) and exists (select * from c) union all select k from c where p > (select n from one) order by k",
			"select k from p where a = ? union all select k from c where p = ? order by k",
			"select sum(a), max(r), min(s) from p union all select max(p), null, min(v) from c",
			"with x as (select k, a from p) select a from x union all select k from x where a = 1",
			"with x as (select k, a from p), y as (select a from x union select k from x) select a from y union all select count(*) from y union all select k from x order by a",
			"with x as (select k, s from p union all select k, v from c) select s, count(*) from x where k > 1 group by s order by s",
			"with x(n, t) as (select k, s from p union all select k, v from c) select t, n from x where n > 1 order by t, n limit 4",
			"with x as (select k, s from p union select k, v from c) select s, count(*) from x where k > 1 group by s having count(*) > 1 order by s",
			"select * from (select k, s from p union all select k, v from c) as x where x.s = 'x' order by x.k",
			"select * from (select k, a, a from p union all select k, p, k from c) where \"a:1\" > 1 order by 1, 2, 3",
			"select distinct s from (select k, s from p union all select k, v from c) order by s desc",
			"select count(*), sum(k), max(s) from (select k, s from p union all select k, v from c)",
			"select max(k) from (select k, s from p union select k, v from c order by 1, 2 limit 3) where s is not null",
			"select k + 1 as z from (select k from (select k from p union all select k from c) where k > 2 union select 3) order by z",
			"select a from p union all select r from p",
			"select a from p union all select s from p union all select b from p",
			"select r as a, a as a from p union all select a, r from p",
			"select a from p union select p from c order by a desc",
			"select r from p union all select r * 1.0 from p",
			"select null as a union all select null union all select a from p order by a",
			"select a from (select null as a) union all select s from p order by a",
			"select case when a > 1 then 'x' else s end, k from p where k > 1 union select v, k from c order by 1, 2",
			"select coalesce(a, 0) + 1 as z from p union all select k from c order by z",
			"select a, a, a, a, a, a, a from p union all select 1, 2, 3, 4, 5, 6, 7 order by 1, 7",
			"select k as \"true\" from p union all select k from c order by 1",
			"select k as i, a as k from p union all select k, p from c order by k, i",
			// A name with its table is one in each arm that reads the table, whether or not the arm writes it so.
			"select k, a from p union all select k, p from c order by p.a, p.k limit 5",
			"select k as x from p union all select k from c order by c.k",
			"select k from p as z union all select k from c as q order by q.k desc",
			"select k, a from p union all select p.a, p.k from p order by p.k, p.a limit 3",
			"select k from (select k from p) as x union all select k from c order by x.k",
			"with x as (select k, a from p) select a, k from x as y union all select k, a from x order by x.k, y.k",
			"select k, a from p union all select * from (select k, p from c) as q order by q.p, k",
			"select a, k from p union all select c.k, p.k from p join c on c.p = p.k order by p.k, c.k",
			"select * from p as z union all select * from p order by z.k, p.s",
			// Values of several types in a body.
			"select x from (select a as x from p union all select case when k = 1 then 1 else 2.5 end from p)",
			"select x from (select case when k = 1 then 1 else 2.5 end as x from p union all select a from p)",
			"select x from (select case when k = 1 then 1 else 2.0 end as x from p union all select case when k = 2 then 1 else 3.0 end from p)",
			"select * from (select 'a' as v union all select * from (select 1 union all select 'b'))",
			"select v from (select s as v from p union all select coalesce(a, s) from p) where v is not null",
			"select n, m from (select null as n, a as m from p union all select null, k from c) order by m, n",
			"with x as (with x as (select 1 as a) select a from x union all select 2) select * from x",
		} {
			var args []any
			for range strings.Count(src, "?") {
				args = append(args, int64(1))
			}
			r := d.run(src, args...)
			is.Equal(t, "", r.got.err, src+": "+r.got.message)
			if strings.LastIndex(src, "order by") > strings.LastIndex(src, ")") {
				is.EqualSlice(t, d.o.run(t, src, args...).rows, r.got.rows, src)
			}
		}
	})
}

func TestEngine_compoundErrors(t *testing.T) {
	const width = "SELECTs to the left and right of %v do not have the same number of result columns"
	d := distinctDuo(t, 0)
	for _, tc := range []struct{ name, src, message string }{
		{"should count the columns of the arms", "select k from p union all select k, p from c", fmt.Sprintf(width, "UNION ALL")},
		{"should name the operator between the arms", "select k, a from p union select k from c", fmt.Sprintf(width, "UNION")},
		{"should count the columns of a *", "select * from p union select * from c", fmt.Sprintf(width, "UNION")},
		{"should count the columns of the last arms first", "select k from p union select k, a from p union all select k from c", fmt.Sprintf(width, "UNION ALL")},
		{"should name a table before it counts the columns", "select k from p union all select k, p from nope", "no such table: nope"},
		{"should name a table of the last arm before one of the first", "select k from nope1 union all select k from nope2", "no such table: nope2"},
		{"should name a column of the last arm before one of the first", "select z from p union all select y from c", "no such column: y"},
		{"should name a column of a later arm", "select k from p union all select y from c", "no such column: y"},
		{"should not find a table of another arm", "select p.k from p union all select p.k from c", "no such column: p.k"},
		{"should name an ambiguous column of an arm", "select 1 union select k from p join c on c.p = p.k", "ambiguous column name: k"},
		{"should not take a position of ORDER BY past the columns", "select k, a from p union all select k, p from c order by 3", "1st ORDER BY term out of range - should be between 1 and 2"},
		{"should not take a name of ORDER BY that no arm has", "select k from p union select p from c order by 1, z", "2nd ORDER BY term does not match any column in the result set"},
		{"should not take a column of ORDER BY that no list has", "select k from p union all select k from c order by a", "1st ORDER BY term does not match any column in the result set"},
		{"should refuse an ORDER BY before an operator", "select k from p order by k union all select k from c", "ORDER BY clause should come after UNION ALL not before"},
		{"should refuse a LIMIT before an operator", "select k from p limit 1 union select k from c", "LIMIT clause should come after UNION not before"},
		{"should refuse an ORDER BY of the last arm that has one", "select 1 order by 1 union select 2 order by 1 union all select 3", "ORDER BY clause should come after UNION ALL not before"},
		{"should refuse an ORDER BY before an operator that s4ql refuses", "select 1 order by 1 intersect select 2", "ORDER BY clause should come after INTERSECT not before"},
		{"should refuse an ORDER BY of an arm in a body", "select * from (select 1 order by 1 union select 2)", "ORDER BY clause should come after UNION not before"},
		{"should count the names of the list of a CTE", "with x(a) as (select k, a from p union all select 1, 2) select a from x", "table x has 2 values for 1 columns"},
		{"should refuse a CTE that an arm of its own reads", "with x as (select 1 union select * from x) select * from x union select 1", ""},
		{"should refuse an aggregate in the WHERE of an arm", "select 1 union all select k from p where k = sum(1)", "misuse of aggregate function sum()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// [duo.run] compares the code, the message, and the offset with SQLite's.
			r := (&duo{t: t, i: d.i, o: d.o}).run(tc.src)
			if tc.message == "" {
				is.Equal(t, "not supported", r.got.err)
				return
			}
			r.is("1/1: " + tc.message)
		})
	}

	t.Run("should take 500 arms and no more", func(t *testing.T) {
		d.run("select 1" + strings.Repeat(" union all select 1", 499)).ok()
		d.run("select 1 as k order by k" + strings.Repeat(" union all select 1", 499)).is("1/1: ORDER BY clause should come after UNION ALL not before")
		d.run("select 1" + strings.Repeat(" union all select 1", 500)).is("1/1: too many terms in compound SELECT")
	})

	t.Run("should refuse what would read more than 1,000 selects", func(t *testing.T) {
		src := "with x0 as (select k from p)"
		for i := range 12 {
			src += fmt.Sprintf(", x%v as (select * from x%v union all select * from x%[2]v)", i+1, i)
		}
		is.Equal(t, "not supported", d.i.query(src+" select count(*) from x12").err)
	})

	t.Run("should number the parameters in the order of the text", func(t *testing.T) {
		d.run("select k, ? from p where k = ? union all select k, ? from c where k = ? order by 1, 2 limit ?", 5, 1, 6, 2, 1).ok()
		is.EqualSlice(t, []string{"1,5"}, d.i.query("select k, ? from p where k = ? union all select k, ? from c where k = ? order by 1, 2 limit ?", 5, 1, 6, 2, 1).rows)
	})
}

func TestEngine_compoundOrderTerms(t *testing.T) {
	t.Run("should count the terms of the ORDER BY before it looks one up", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, term := range []string{"z", "9", "1"} {
			src := "select k from p union all select k from c order by " + strings.Repeat("1, ", 2000) + term
			want := d.o.runAsWritten(t, src)
			is.Equal(t, "1/1: too many terms in ORDER BY clause", want.err)
			got := d.i.query(src)
			is.Equal(t, fmt.Sprint(want.err, " at ", want.offset), fmt.Sprint(got.err, " at ", got.offset))
		}
		checkNamed(t, d, true, "select k from p union all select k from c order by "+strings.Repeat("1, ", 1999)+"z")
	})
}

// TestEngine_compoundEvaluation has the errors of the rows, whose place SQLite shares where the error is one
// of its own: a text over the limit on the length of a value.
func TestEngine_compoundEvaluation(t *testing.T) {
	setup := func(t *testing.T) *duo {
		return newDuo(t, 1000, "create table t (k int primary key, s text) strict, without rowid",
			"insert into t values (1, 'a')", "insert into t values (2, '"+strings.Repeat("b", 400)+"')", "insert into t values (3, 'c')")
	}
	const tooBig, wide = "18/18: string or blob too big", "s || s || s"
	for _, tc := range []struct {
		name, src, err string
		before         []string
	}{
		{"should give the rows of an arm before the error of a later one", "select 'x' union all select " + wide + " from t where k = 2", tooBig, []string{`"x"`}},
		{"should give no row of a later arm after an error", "select " + wide + " from t where k = 2 union all select 'x'", tooBig, nil},
		{"should give no row of a UNION before the error of a later arm", "select 'x' union select " + wide + " from t where k = 2", tooBig, nil},
		{"should give no row of an ORDER BY before the error of a later arm", "select 'x' as a union all select " + wide + " from t where k = 2 order by a", tooBig, nil},
		{"should read every arm for a LIMIT", "select 'x' as a union all select " + wide + " from t where k = 2 order by a limit 1", tooBig, nil},
		{"should run no arm for LIMIT 0", "select 'x' as a union all select " + wide + " from t where k = 2 order by a limit 0", "", nil},
		{"should run no arm behind a false constant", "select * from (select 'x' as a union all select " + wide + " from t) where 1 = 2", "", nil},
		{"should give the error of the first arm that fails", "select a from (select k / 1 as a from t where " + wide + " <> '' union all select k from t) where a > 0 order by a", tooBig, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			r := d.run(tc.src)
			r.is(tc.err)
			is.EqualSlice(t, tc.before, r.got.before)
		})
	}

	t.Run("should give the offset of the arm that fails", func(t *testing.T) {
		d := setup(t)
		got := d.i.query("select k from t where k = 1 union all select 1 / (k - 2) from t where k = 2")
		is.Equal(t, "evaluation error", got.err)
		is.True(t, strings.Contains(got.message, "(at offset 45)"), got.message)
		is.EqualSlice(t, []string{"1"}, got.before)
	})
}

func TestEngine_compoundOrder(t *testing.T) {
	d := distinctDuo(t, 0)
	// drawn are the orders of rows over some seeds.
	drawn := func(t *testing.T, src string) []string {
		t.Helper()
		defer d.i.e.SetSeed(0)
		var seen []string
		for seed := range uint64(48) {
			d.i.e.SetSeed(seed)
			got := d.i.query(src)
			is.Equal(t, "", got.err, got.message)
			if order := strings.Join(got.rows, " "); !slices.Contains(seen, order) {
				seen = append(seen, order)
			}
		}
		slices.Sort(seen)
		return seen
	}

	t.Run("should give the arms of UNION ALL in the order of the text, each in a direction of its own", func(t *testing.T) {
		is.EqualSlice(t, []string{"1 2 8 9", "1 2 9 8", "2 1 8 9", "2 1 9 8"},
			drawn(t, "select k from p where k < 3 union all select k + 7 from c where k < 3"))
	})

	t.Run("should draw one direction for the rows of a UNION", func(t *testing.T) {
		is.EqualSlice(t, []string{"1 2 3 4 5 6 7", "7 6 5 4 3 2 1"}, drawn(t, "select k from p union select k from c"))
	})

	t.Run("should draw the order of the columns that an ORDER BY of a UNION leaves out", func(t *testing.T) {
		is.EqualSlice(t, []string{"1,1 2,1 1,2 2,2", "2,1 1,1 2,2 1,2"},
			drawn(t, "select 1 as a, 1 as b union select 2, 2 union select 1, 2 union select 2, 1 order by b"))
	})

	t.Run("should keep the order of the arms for the rows that tie in the ORDER BY of a UNION ALL", func(t *testing.T) {
		is.EqualSlice(t, []string{`1,"p" 1,"c"`}, drawn(t, "select k, 'p' from p where k = 1 union all select k, 'c' from c where k = 1 order by 1"))
	})
}

func TestEngine_compoundTransaction(t *testing.T) {
	t.Run("should read the writes of its transaction in every arm", func(t *testing.T) {
		d := distinctDuo(t, 0)
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.i.exec("insert into p values (9, 9, null, null, null)").err)
		is.Equal(t, "", d.i.exec("insert into c values (9, 9, null)").err)
		is.EqualSlice(t, []string{"9", "9"}, d.i.query("select k from p where k > 8 union all select k from c where k > 8").rows)
		is.EqualSlice(t, []string{"9"}, d.i.query("select k from p where k > 8 union select k from c where k > 8").rows)
		is.NotError(t, d.i.c.Rollback(t.Context()))
		is.Equal(t, 0, len(d.i.query("select k from p where k > 8 union all select k from c where k > 8").rows))
	})
}

func TestEngine_compoundSpool(t *testing.T) {
	const rows, limit = 300, 6000
	open := func(t *testing.T) *instance {
		t.Helper()
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = limit
		i.open(true, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, a int) strict, without rowid").err)
		for k := range rows {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, %v)", k, k%5)).err)
		}
		return i
	}

	t.Run("should keep nothing of the rows of a UNION ALL", func(t *testing.T) {
		i := open(t)
		for _, q := range []string{
			"select k, a from t union all select a, k from t",
			"select count(*), sum(k) from (select k, a from t union all select a, k from t)",
		} {
			_, err := givenRows(t, i, q)
			is.NotError(t, err, q)
		}
	})

	t.Run("should charge the statement for the rows of a UNION and of an ORDER BY", func(t *testing.T) {
		i := open(t)
		for _, q := range []string{
			"select k, a from t union select a, k from t",
			"select k, a from t union all select a, k from t order by 1, 2",
			"select count(*) from (select k, a from t union select a, k from t)",
		} {
			_, err := givenRows(t, i, q)
			is.Error(t, core.ErrSpoolLimit, err, q)
		}
	})
}

// TestEngine_compoundRefusals has the refusals of the engine and of the statement pass.
func TestEngine_compoundRefusals(t *testing.T) {
	const (
		intersect = "INTERSECT"
		except    = "EXCEPT"
		values    = "VALUES in a compound SELECT"
		position  = "expression in ORDER BY"
		order     = "ORDER BY without LIMIT in a CTE or a subquery in FROM"
	)
	for _, tc := range []struct{ refused, message string }{
		{"select a from p intersect select p from c", intersect},
		{"select a, s from p intersect select p, v from c", intersect},
		{"select k from p intersect select k from c", intersect},
		{"select a from p except select p from c", except},
		{"select a from p except select k from c", except},
		{"select k from p except select k from c", except},
		{"select k, a from p union all values (8, 9), (9, null)", values},
		{"select k, a from p union all select k, p from c limit 20", "LIMIT on a compound SELECT without ORDER BY"},
		{"select k, a from p union all select k, p from c order by a limit 20", "LIMIT on a compound SELECT whose rows can tie in the ORDER BY"},
		{"select k, a + 1 from p union all select k, p from c order by a + 1", position},
		{"select a from p union select r from p where k <> 3", "values of several types in result column 1 of a compound SELECT with UNION"},
		{"select a from p union select s from p", "values of several types in result column 1 of a compound SELECT with UNION"},
		{"select k, a from p union all select k, r from p order by a", "values of several types in result column 2 of a compound SELECT with ORDER BY"},
		{"select max(r) from (select r from p union all select a from p)",
			"integers and reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select v / 2 as v from (select case when k = 1 then 5 else 1.5 end as v from p union all select r from p)",
			"integers and reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select max(v) from (select null as v union all select case when k = 1 then 5 else 1.5 end from p union all select r from p)",
			"integers and reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select v from (select a as v from p union all select * from (select r from p union all select x'41'))",
			"values of several types beside reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select v from (select s as v from p union all select a from p union all select r from p)",
			"values of several types beside reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select count(*) from (select s as v from p union select 1 union select 1.0)",
			"values of several types beside reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select v from (select 'x' as v union all select 1 union all select 'y' union all select 2.5 order by 1 limit 3)",
			"values of several types beside reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select v from (select r as v from p union all select a from p union all select coalesce(r, 'n/a') from p)",
			"values of several types beside reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select v from (select coalesce(r, 'n/a') as v from p union all select r from p)",
			"values of several types beside reals in result column 1 of a compound SELECT in a CTE or a subquery in FROM"},
		{"select 'b' union all select 'a' order by 'b' limit 1", position},
		{"with x as (select k from p union all select k from c order by k) select k from x", order},
		{"with x as (select k from p union all select k from c order by k) select sum(k) from x", order},
		{"select k from p where exists (select * from e union all select * from e) or k = 1",
			"compound SELECT in EXISTS"},
		{"select a from p union all select p from c except select k from c where k < 3", except},
		{"select v from (select a as v from p union all select s from p) where v = 1", "an integer literal compared with the column v of type one of several"},
		{"select distinct v from (select a as v from p union all select s from p)", "values of several types in DISTINCT"},
		{"select v from (select a as v from p union all select s from p) order by v", "values of several types in ORDER BY"},
	} {
		t.Run(tc.refused, func(t *testing.T) {
			d := distinctDuo(t, 0)
			got := d.i.query(tc.refused)
			is.Equal(t, "not supported", got.err)
			message, _, _ := strings.Cut(got.message, " (at offset")
			is.Equal(t, "s4ql: not supported: "+tc.message, message)
			is.Equal(t, "", d.o.run(t, tc.refused).err)
		})
	}

	t.Run("should give each type of a compound in a body a column of its own", func(t *testing.T) {
		distinctDuo(t, 0).run("select v, s from (select r as v, case when r is null then 'n/a' end as s from p union all select r, null from p)").ok()
	})
}

func TestEngine_compoundPlan(t *testing.T) {
	s, err := stmt.Check("select k from t union all select k from u where v = 1 union select 1 order by k limit 2")
	is.NotError(t, err)
	is.Equal(t, `query
  project distinct *
    limit 2
      order by k
        scan body
arm 1
  project k
    scan t
union all arm 2
  project k
    filter v = 1
      scan u
union arm 3
  project 1
    values ()
`, engine.Format(engine.NewPlan(s)))
}

// TestEngine_compoundSurvivor has the row that shows of those that a UNION takes for equal: 0.0 or -0.0 is all that
// they can differ in.
func TestEngine_compoundSurvivor(t *testing.T) {
	d := newDuo(t, 0, "create table t (k int primary key, h int, r real) strict, without rowid", "insert into t values (1, -1, 0.5), (2, 1, 2.0), (3, 0, -1.0), (4, 2, 0.5)",
		"create table u (k int primary key, h int) strict, without rowid", "insert into u values (1, 1), (2, -1)")
	for _, src := range []string{
		"select 0.0 union select -0.0",
		"select -0.0 union select 0.0",
		"select 0.0 as z union select -0.0 order by z",
		"select 0.0 as z union select -0.0 order by z desc limit 5",
		"select 0.0 as z union select 3.0 union select -0.0 union select 2.0 order by z limit 1",
		"select 0.0 as z union select 3.0 union select -0.0 union select 2.0 order by z desc limit 3",
		"select 0.0 union select -0.0 union select 0.0",
		"select 0.0 union select -0.0 union select 7.0",
		"select 0.0 union all select -0.0 union select 7.0",
		"select -0.0 union all select 0.0 union select 7.0",
		"select 0.0 union select -0.0 union all select 0.0",
		"select 0.0 union select -0.0 union all select 0.0 union select 7.0",
		"select 7.0 union all select 0.0 union all select -0.0 union select 7.0 union all select 1.0",
		"select h * 0.0 from t union select h * 0.0 from u",
		"select h * 0.0 from u union select h * 0.0 from t",
		"select h * 0.0 from t union select h * 0.0 from u where h > 5",
		"select h * 0.0 from t union select -7.0",
		"select h * 0.0, r from t union select h * -0.0, r from t",
		"select r, h * 0.0, k from t union select r, h * -0.0, k from t where k < 3 union all select 1.0, -0.0, 9",
		"select null, h * 0.0 from t union select null, h * -0.0 from u order by 2, 1",
		"select z from (select h * 0.0 as z from t union select h * 0.0 from u)",
		"select z, count(*) from (select h * 0.0 as z from t union select h * 0.0 from u) group by z",
		"select distinct z from (select h * 0.0 as z from t union all select h * 0.0 from u)",
		"select z, count(*) from (select h * 0.0 as z from t union all select h * 0.0 from u) group by z",
		"select min(z), max(z) from (select h * 0.0 as z from u union all select h * 0.0 from t)",
		"with x as (select 0.0 as z union select -0.0) select z from x union all select z from x",
		"with x as (select 0.0 as z union select -0.0) select z from x union select 0.0",
		"select * from (select 0.0 union select -0.0) union all select * from (select -0.0 union select 0.0)",
		"select * from (select 0.0 as z union select -0.0) where z = 0.0",
		"select 0.0 union select * from (select -0.0 union select 0.0)",
	} {
		want := d.o.run(t, src)
		is.Equal(t, "", want.err, src)
		for seed := range uint64(12) {
			d.i.e.SetSeed(seed)
			got := d.i.queryValues(src, nil)
			is.Equal(t, want.columns, got.columns, src)
			slices.Sort(got.rows)
			is.Equal(t, strings.Join(slices.Sorted(slices.Values(want.rows)), " "), strings.Join(got.rows, " "), src)
		}
	}

	t.Run("should refuse every other pair of equal values that differ, an integer and a real", func(t *testing.T) {
		const mixed = "case when k > 2 then 1 else 1.0 end"
		for _, src := range []string{
			"select 1 union select 1.0", "select k from t union select r from t", "select " + mixed + " from t union select 7",
			"select " + mixed + " as x from t union all select 7 union select 8", "select distinct " + mixed + " from t",
			"select " + mixed + " as x from t group by x", "select max(" + mixed + ") from t",
			"select distinct x from (select k as x from t union all select r from t)", "select x, count(*) from (select " + mixed + " as x from t union all select 7) group by x",
			"with x as (select " + mixed + " as x from t) select x from x union select x from x", "select min(x) from (select k as x from t union all select r from t)",
		} {
			got := d.i.query(src)
			is.Equal(t, "not supported", got.err, src)
			is.True(t, strings.Contains(got.message, "several types") || strings.Contains(got.message, "integers and reals"), got.message)
		}
	})
}

func TestEngine_compoundMixed(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, a int not null, z real not null, v int not null, s text) strict, without rowid", "create index tz on t (z desc, v)",
		"insert into t values (1, 1, 2.0, 9223372036854775807, 'b'), (2, 1, 3.0, -5, 'a'), (3, 2, 0.0, 7, null), (4, 2, -0.0, 6, 'c'), (5, 1, 1.0, -9223372036854775807, 'a')",
		"create table p (k int primary key, a int not null) strict, without rowid", "insert into p values (1, 2), (2, 1)",
	}
	// ties has the zeros of the rows 3 and 4 in another order than its arms, and sums an overflow that only the sorted rows have.
	const (
		ties = "select a, z, v from t where k < 3 union select a, z, v from t where k = 3 union all select a, z, v from t where k = 4"
		sums = "select 1 as g, v from t where k = 1 union select 1, -2 union all select 1, v from t where k = 5 union all select 1, 5"
	)

	t.Run("should give the rows of a UNION and those of the arms after it sorted together, in a body", func(t *testing.T) {
		for _, src := range []string{
			"select distinct z from (" + ties + ")", "select min(z) from (" + ties + ")", "select max(z) from (" + ties + ") where a = 2", "select a, min(z) from (" + ties + ") group by a",
			"select z, count(*) from (" + ties + ") group by z", "with x as (" + ties + ") select z from x union select 9.0", "with x as (" + ties + ") select z from x union all select 9.0 union select 0.5",
			"with x as (" + ties + ") select min(x.z) from x as x join x as y on y.a = x.a", "with x as (" + ties + ") select p.k, min(x.z) from p join x on x.a = p.a group by p.k",
			"with x as (" + ties + "), y as (select z, a from x where a = 2) select distinct z from y", "select distinct z from (select z from (" + ties + ") union all select 7.0)",
			"select distinct z from (select z from (" + ties + ") union select 7.0 union all select 0.0)",
			"with x as (" + sums + ") select sum(v) from x where v < 0", "select sum(v) from (" + sums + " union all select 1, 0)", "with x as (" + sums + ") select g, sum(v), count(*) from x group by g",
			"with x as (select s, 1 as v from t union select null, 9223372036854775807 union all select 'zz', 2 union all select 'aa', -9223372036854775807) select sum(v) from x",
			"select sum(v) from (select x'00' as b, 9223372036854775807 as v union select x'01', -9 union all select x'', 1 union all select x'02', -100)",
			"select sum(v) from (select 5 as a, 1 as v union select 6, 2 union all select 1, 9223372036854775807 union all select 4, -100)",
			"select sum(v), avg(v), count(*) from (" + ties + " order by 1, 2, 3 limit 3)",
		} {
			t.Run(src, func(t *testing.T) { newDuo(t, 0, setup...).draws(false, src) })
		}
	})

	t.Run("should give them in the direction of the UNION where nothing takes them, and those of a statement as they come", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		const compound = "select k from t where k in (2, 4) union select 6 union all select k from t where k in (3, 5)"
		seen := func(src string) []string {
			var orders []string
			for seed := range uint64(48) {
				d.i.e.SetSeed(seed)
				if order := strings.Join(d.i.query(src).rows, " "); !slices.Contains(orders, order) {
					orders = append(orders, order)
				}
			}
			return slices.Sorted(slices.Values(orders))
		}
		is.EqualSlice(t, []string{"2 3 4 5 6", "6 5 4 3 2"}, seen("select * from ("+compound+")"))
		is.EqualSlice(t, []string{"2 4 6 3 5", "2 4 6 5 3", "6 4 2 3 5", "6 4 2 5 3"}, seen(compound))
	})

	t.Run("should refuse a zero that the order of the groups of a sorted arm decides", func(t *testing.T) {
		const arm = "select a, z * 0.0 as z, max(k) as k from t group by a, z * 0.0"
		for _, src := range []string{"select 1, 1.0, 1 union select 2, 2.0, 2 union all " + arm, arm + " union select 1, 1.0, 1 union all select 2, 2.0, 2"} {
			got := newDuo(t, 0, setup...).i.query(src)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX"), src+": "+got.message)
		}
	})

	t.Run("should charge the statement for the rows of the arms after the UNION in a body, and not in a statement", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = 6000
		i.open(true, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, a int) strict, without rowid").err)
		for k := range 300 {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, 1)", k)).err)
		}
		const compound = "select 1, 2 union select 1, 3 union all select k, a from t"
		_, err := givenRows(t, i, compound)
		is.NotError(t, err)
		_, err = givenRows(t, i, "select count(*) from ("+compound+")")
		is.Error(t, core.ErrSpoolLimit, err)
	})
}

func TestEngine_compoundAccess(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, q := range []string{
		"create table t (k int primary key, a int, b int) strict, without rowid", "create index ta on t (a)",
		"create table u (k int primary key, t int) strict, without rowid", "create index ut on u (t)",
		"insert into t values (1, 1, 1)", "insert into t values (2, 1, 1)", "insert into t values (3, 2, 1)", "insert into t values (4, 2, null)",
		"insert into u values (1, 1)", "insert into u values (2, 1)", "insert into u values (3, 9)",
	} {
		is.Equal(t, "", i.exec(q).err, q)
	}
	for _, tc := range []struct {
		name, q string
		want    map[string]string
	}{
		{"should say how each arm reads its table", "select k from t where a = 2 union all select k from u where k = 3 union all select k from u",
			map[string]string{"statement.kind": "select", "statement.table": "t", "statement.arms": "3", "statement.arms.table": "t,u,u", "statement.arms.access": "index,primary_key,full_scan",
				"statement.arms.rows": "2,1,3", "statement.access": "full_scan", "statement.index": "", "statement.rows_read": "6", "statement.rows": "6",
				"statement.bodies": "", "statement.direction": "", "statement.distinct.rows": ""}},
		{"should count the rows that a UNION compares", "select k from t union select k from u",
			map[string]string{"statement.arms": "2", "statement.arms.rows": "4,3", "statement.distinct.rows": "7", "statement.rows_read": "7", "statement.rows": "4", "statement.spool_rows": "4", "statement.spool_bytes": "84"}},
		{"should have the arms before the last UNION and after it", "select k from t where k = 1 union select k from u where k = 1 union all select 7",
			map[string]string{"statement.arms": "3", "statement.arms.table": "t,u,", "statement.arms.access": "primary_key,primary_key,", "statement.arms.rows": "1,1,1", "statement.rows": "2"}},
		{"should read no arm for LIMIT 0", "select k from t union all select k from u order by k limit 0",
			map[string]string{"statement.arms": "2", "statement.arms.access": "none,none", "statement.access": "none", "statement.arms.rows": "0,0", "statement.rows_read": "0"}},
		{"should have the subqueries of every arm in the order of the text", "select k from t where a = (select max(t) from u where k = 1) union all select k from u where t in (select k from t)",
			map[string]string{"statement.subqueries": "2", "statement.subqueries.access": "primary_key,full_scan", "statement.arms.rows": "2,2"}},
		{"should have the subqueries of the bodies of an arm, the innermost first", "select k from (select k from t where k > (select min(k) from u) order by k limit 2) as x where exists (select * from u where k = 3) union all select 0",
			map[string]string{"statement.subqueries": "2", "statement.subqueries.access": "full_scan,primary_key"}},
		{"should have the bodies of the arms and the one that is the compound", "select max(k) from (select k from (select k, a from t) where a = 1 union all select n from (select count(*) as n from u))",
			map[string]string{"statement.bodies": "merged,streamed,merged", "statement.arms": "2", "statement.arms.table": "t,u", "statement.arms.access": "index,full_scan", "statement.arms.rows": "2,1", "statement.rows": "1"}},
		{"should have the table of the join of an arm", "select u.k from u join t on t.k = u.t union all select k from t where k = 1",
			map[string]string{"statement.arms.table": "u,t", "statement.arms.access": "full_scan,primary_key", "statement.arms.rows": "2,1", "statement.join.kind": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i.e.SetSeed(0)
			got := i.query(tc.q)
			is.Equal(t, "", got.err, got.message)
			ev, _ := h.last(t)
			for k, v := range tc.want {
				is.Equal(t, v, ev[k], k)
			}
		})
	}

	t.Run("should count an OR of a CTE that two arms read once", func(t *testing.T) {
		is.Equal(t, "", i.query("with x as (select k from t where a = 1 or b = 1) select k from x union all select k from x where k = 1 or k = 2").err)
		ev, _ := h.last(t)
		is.Equal(t, "2", ev["statement.ors"])
	})
}

// judgeCompound compares the answer got of the engine to the call c of the select s, which has a compound in
// it, and the event of the statement, or nil, with [stmttest.CompoundModel] on the database of o, as [judgeBody]
// does, and its rows with those that SQLite gives for the text. An error of the names, the columns, or the ORDER BY is
// SQLite's own, with its offset.
func judgeCompound(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	if se := o.prepare(t, c.Src); se != nil {
		want := sqliteAnswer(t, se)
		if got.err != want.err || got.offset != se.Offset {
			return fail("the engine gives %v at the offset %v, and SQLite %v at %v", got, got.offset, want, se.Offset)
		}
		if count != nil {
			message := want.err
			for _, known := range []string{"no such ", "do not have the same number of result columns", "term out of range", "does not match any column", "clause should come after"} {
				if strings.Contains(message, known) {
					message = strings.TrimSpace(known)
				}
			}
			count("SQLite's error of a compound: " + message)
		}
		return ""
	}
	if failure := judgeForm(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	args := oracleArgs(c.Args)
	table := func(n stmt.Name) stmttest.JoinTable {
		if _, columns := o.columns(t, n.Value); columns == nil {
			return stmttest.JoinTable{}
		}
		return o.joinTable(t, n)
	}
	m, err := stmttest.PlanCompound(s, args, table, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of compounds does not hold the statement: %v", err)
	}
	if c.Refusal != "" {
		// The model has no types, for which s4ql can refuse the arms, and which [judgeRefusal] judges then.
		if refusals, err := m.Refusals(); err != nil || refusals == nil {
			return ""
		}
	}
	failure, err := m.Judge(o.outcome(t, s, got, event), count)
	switch {
	case err != nil:
		return fail("the model of compounds fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && c.Query:
		text := textAnswer(t, o, c.Src, args, got)
		switch {
		case text.String() == got.String():
		case otherZero(t, o, c.Src, args, s, got, text):
			if count != nil {
				count(otherZeroKind)
			}
		default:
			kind := ""
			if o.reals {
				kind = ordersOtherwise(t, o, c.Src, args, s, got, text)
			}
			if kind == "" {
				return fail("%v", againstText(got, text))
			}
			if count != nil {
				count(kind)
			}
		}
	}
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("follows a refusal: " + c.Follows)
	}
	return ""
}
