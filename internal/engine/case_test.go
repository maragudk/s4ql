package engine_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

// caseSetUp has NULL in every column that takes it, 0 and 1 in g, and both signs of r.
var caseSetUp = []string{
	"create table t (k int primary key, g int, h int not null, r real, s text, b blob) strict, without rowid",
	"create index t_g on t (g)",
	"insert into t values (1, 1, 10, 0.5, 'a', x'01')",
	"insert into t values (2, null, 20, null, null, null)",
	"insert into t values (3, 0, 30, -1.5, 'A', x'')",
	"insert into t values (4, 1, 40, 0.0, '', x'ff')",
	"insert into t values (5, 2, 50, 2.5, 'b', null)",
	"insert into t values (6, null, 0, 1.0, 'c', x'02')",
	"create table u (k int primary key, t int, n int) strict, without rowid",
	"create index u_t on u (t)",
	"insert into u values (0, null, 7)",
	"insert into u values (1, 1, null)",
	"insert into u values (2, 1, 5)",
	"insert into u values (3, 9, 6)",
}

// TestEngine_case checks CASE, coalesce, ifnull, nullif, and iif in every place of a statement that takes
// an expression, against SQLite.
func TestEngine_case(t *testing.T) {
	type query struct {
		src  string
		args []any
	}

	t.Run("should give SQLite's values in a select list", func(t *testing.T) {
		d := newDuo(t, 0, caseSetUp...)
		for _, c := range []query{
			// The first argument that is not NULL, of two and of many.
			{"select k, coalesce(g, h), coalesce(null, g, null, h), coalesce(s, 'none'), coalesce(b, x'00'), coalesce(r, 9.5) from t order by k", nil},
			{"select k, ifnull(g, -1), ifnull(s, lower('X')), ifnull(null, g), ifnull(g, null) from t order by k", nil},
			{"select coalesce(?, ?, 3), ifnull(?, 'x'), coalesce(null, null)", []any{nil, int64(2), nil}},
			// NULL where both are equal, and the first where one is NULL.
			{"select k, nullif(g, 1), nullif(1, g), nullif(s, 'a'), nullif(r, 0.0), nullif(r, -0.0), nullif(b, x'01'), nullif(null, g), nullif(g, null) from t order by k", nil},
			{"select nullif(?, ?), nullif(?, 2), nullif('a', 'A')", []any{int64(1), int64(1), nil}},
			// Both names, with and without a last value, and with several conditions.
			{"select k, iif(g = 1, 'one', 'other'), iif(g = 1, 'one'), if(g = 1, s, null), iif(g = 1, 1, g = 0, 2, 3), if(g is null, 1, s is null, 2) from t order by k", nil},
			// The first WHEN that is true, also where a later one is true too, and NULL without an ELSE.
			{"select k, case when g = 1 then 'one' when g >= 0 then 'some' when g <= 1 then 'few' end from t order by k", nil},
			{"select k, case when g > 0 and h > 10 then h when s is not null and g is null then -1 else 0 end from t order by k", nil},
			{"select k, case when g in (1, 2) then 'in' when g not in (1, 2) then 'not in' else 'null' end, case when g in (5, null) then 1 when g not in (5, null) then 2 end from t order by k", nil},
			// NULL is equal to nothing, also to NULL.
			{"select k, case g when 1 then 'one' when null then 'null' when 0 then 'zero' else 'other' end, case null when null then 1 else 2 end from t order by k", nil},
			{"select k, case s when 'A' then 1 when lower('A') then 2 end, case r when 0.0 then 'zero' when 0.5 then 'half' end, case b when x'' then 'empty' when x'FF' then 'ff' else 'b' end from t order by k", nil},
			// One inside another, in each operand, and beside operators.
			{"select k, coalesce(nullif(g, 1), nullif(h, 20), 0), case coalesce(g, 5) when 5 then ifnull(s, 'none') else nullif(s, 'a') end from t order by k", nil},
			{"select k, 1 + coalesce(g, 0) * 2, -ifnull(g, 7), 'x' || coalesce(s, '-') || 'y', hex(coalesce(b, x'aa')), lower(iif(g = 1, 'ONE', s)) from t order by k", nil},
			{"select k, case when case when g = 1 then 1 else 0 end = 1 then case when h > 10 then 'big' else 'small' end end from t order by k", nil},
			// SQLite's words in any case, and quoted names beside them.
			{`select k, CASE "g" WHEN 1 THEN 'x' ELSE 'y' END, CoAlEsCe("g", 0), IIF(g=1,1,0) from t order by k`, nil},
			// Values of several types, each as its row gives it.
			{"select k, coalesce(g, 'none'), coalesce(r, 0), case when g = 1 then s when g = 0 then b else h end from t order by k", nil},
			{"select k, coalesce(r, g) + 1, hex(coalesce(s, b)) from t order by k", nil},
		} {
			d.run(c.src, c.args...).ok()
		}
	})

	t.Run("should give the declared type of no column, and the text of the expression as its name", func(t *testing.T) {
		d := newDuo(t, 0, caseSetUp...)
		a := d.run("select coalesce(g, 0), case when k = 1 then g end, nullif(k, 2) as n from t where k = 1")
		is.Equal(t, "coalesce(g, 0) , case when k = 1 then g end , n ", a.got.columns)
	})

	t.Run("should compute no operand that SQLite does not take, and fail with the first that is taken", func(t *testing.T) {
		d := newDuo(t, 0, caseSetUp...)
		for _, src := range []string{
			"select coalesce(1, 1 / (1 - 1)), ifnull(1, 1 / (1 - 1)), iif(1 = 1, 1, 1 / (1 - 1)), iif(1 = 2, 1 / (1 - 1), 2)",
			"select case when 1 = 1 then 1 when 1 / (1 - 1) = 1 then 2 else 1 / (1 - 1) end, case 1 when 1 then 1 when 1 / (1 - 1) then 2 end, case 1 when 2 then 1 / (1 - 1) end",
			"select case when 1 = 2 and 1 / (1 - 1) = 1 then 1 end, case when 1 = null and 1 / (1 - 1) = 1 then 1 end",
			"select k, case when g <> 0 then 6 / g end, coalesce(g, 1 / h) from t where k <> 6 order by k",
			"select k, iif(h > 0, 100 / h, 0) from t order by k",
			"select k, case when g is null then 0 else 9223372036854775806 + g end from t where g < 2 order by k",
			"select count(*) from t where case when g <> 0 then 6 / g else 0 end = 6",
			"select sum(case when h > 0 then 100 / h else 0 end) from t",
		} {
			d.run(src).ok()
		}
		for _, c := range []struct {
			// what fails, at the text at.
			src, what, at string
			before        int
		}{
			{"select coalesce(null, 1 / (1 - 1), 2)", "division by zero in /", "1 / (", 0},
			{"select nullif(null, 1 / (1 - 1))", "division by zero in /", "1 / (", 0},
			{"select nullif(1 / (1 - 1), 2 / (1 - 1))", "division by zero in /", "1 / (", 0},
			{"select case 1 / (1 - 1) when 1 then 1 end", "division by zero in /", "1 / (", 0},
			{"select case 1 when 2 then 1 when 3 / (1 - 1) then 2 end", "division by zero in /", "3 / (", 0},
			{"select iif(1 = 1 and 1 / (1 - 1) = 1, 1, 2)", "division by zero in /", "1 / (", 0},
			{"select k, case when g = 0 then 6 / g else 1 end from t order by k", "division by zero in /", "6 / g", 2},
			{"select k, case when g = 0 then 6 / g else 1 end from t order by k desc", "division by zero in /", "6 / g", 3},
			{"select k, coalesce(g, 9223372036854775807 + h) from t order by k", "integer overflow in +", "9223", 1},
			{"select k from t where coalesce(g, 1 / (1 - 1)) = 1", "division by zero in /", "1 / (", -1},
			{"select sum(coalesce(g, 1 / (1 - 1))) from t", "division by zero in /", "1 / (", 0},
		} {
			a := d.i.query(c.src)
			is.Equal(t, evaluationError, a.err, c.src)
			is.Equal(t, fmt.Sprintf("s4ql: %v (at offset %v)", c.what, strings.Index(c.src, c.at)), a.message, c.src)
			if c.before >= 0 {
				is.Equal(t, c.before, len(a.before), c.src)
			}
		}
	})

	t.Run("should give SQLite's rows with a choice in WHERE, ON, GROUP BY, HAVING, ORDER BY of its alias, and an aggregate", func(t *testing.T) {
		d := newDuo(t, 0, caseSetUp...)
		for _, c := range []query{
			{"select k from t where coalesce(g, 0) = 0 order by k", nil},
			{"select k from t where nullif(g, 1) = ? order by k", []any{int64(0)}},
			{"select k from t where case when g is null then h else g end > 5 order by k desc limit 2", nil},
			{"select k from t where g = coalesce(null, 1) order by k", nil},
			{"select k from t where k = iif(1 = 1, 3, 4)", nil},
			{"select k from t where ifnull(s, '') in ('', 'A') and case s when 'A' then 0 else 1 end = 1 order by k", nil},
			{"select k from t where h > coalesce(g, 0) * 10 and coalesce(?, 0) = 0 order by k", []any{nil}},
			{"select k from t where coalesce(null, 0) = 1", nil},
			{"select k, coalesce(g, 9) as n from t order by n, k", nil},
			{"select k, case when s is null then '~' else lower(s) end as n from t order by n desc, k limit 3", nil},
			{"select coalesce(g, -1) as n, count(*) from t group by coalesce(g, -1) order by n", nil},
			{"select case when g is null then 'none' when g > 0 then 'some' else 'zero' end as kind, count(*), sum(h) from t group by case when g is null then 'none' when g > 0 then 'some' else 'zero' end order by kind", nil},
			{"select g, sum(case when h >= 20 then 1 else 0 end), sum(iif(h >= 20, h, 0)), count(nullif(h, 10)), count(case when r > 0.0 then 1 end) from t group by g order by g", nil},
			{"select g, count(*) from t group by g having coalesce(max(r), 0.0) > 0.2 order by g", nil},
			{"select g, case when count(*) > 1 then 'many' else 'one' end as n from t group by g having case when g is null then 1 else 0 end = 0 order by g", nil},
			{"select coalesce(sum(g), 0), coalesce(max(s), 'none'), ifnull(avg(r), 0.0), nullif(count(*), 0) from t where k > 100", nil},
			{"select sum(case when g = 1 then 1 else 0 end), min(coalesce(g, 5)), max(nullif(s, 'c')), avg(iif(g = 1, h, null)), sum(coalesce(r, 1)), sum(coalesce(g, 0.5)) from t", nil},
			{"select a.k, b.k, coalesce(b.n, -1), case when b.k is null then 'none' else 'some' end from t as a left join u as b on b.t = a.k order by a.k, b.k", nil},
			{"select a.k, b.k from t as a left join u as b on b.t = a.k and coalesce(b.n, 5) = 5 order by a.k, b.k", nil},
			{"select a.k, b.k from t as a left join u as b on b.t = a.k and b.k = coalesce(a.g, 0) order by a.k, b.k", nil},
			{"select a.k, b.k from t as a left join u as b on b.t = a.k where coalesce(b.n, 0) = 0 order by a.k, b.k", nil},
			{"select a.k, sum(case when b.k is null then 0 else 1 end), coalesce(sum(b.n), 0) from t as a left join u as b on b.t = a.k group by a.k order by a.k", nil},
			{"select k from t where h = (select coalesce(max(n), 0) * 10 - 40 from u)", nil},
			{"select k from t where exists (select * from u where coalesce(n, 0) = 0) order by k", nil},
			// A sum of integers and reals inside another expression.
			{"select sum(coalesce(r, 0)) + 1, -sum(coalesce(r, g)), coalesce(sum(coalesce(r, 0)), 0), sum(coalesce(r, 0)) is null, nullif(1, 2) from t", nil},
			{"select g, count(*) from t group by g having sum(coalesce(r, 0)) is not null order by g", nil},
			{"select case when sum(coalesce(r, 0)) is null then 'none' else 'some' end from t where k > 100", nil},
			// A condition that is grouped by, again inside a CASE.
			{"select case when g is null then 'none' else 'some' end, count(*) from t group by g is null order by g is null", nil},
			{"select g > 0, iif(g > 0 and count(*) > 1, 1, 0), count(*) from t group by g > 0 having case when g > 0 then 1 else 0 end = 1", nil},
			{"select case when g in (0, 1) and h >= 0 then 1 when g not in (0, 1) then 2 else 3 end, h >= 0, count(*) from t group by g in (0, 1), g not in (0, 1), h >= 0 order by g in (0, 1)", nil},
			// The negation of a CASE, in each place that takes a value.
			{"select k, -case when g = 1 then 2 else 3 end, 5 - -case g when 1 then 2 end, -iif(g = 1, 1, 2) from t order by k", nil},
			{"select k from t where -case when g = 1 then 2 end = -2 order by k", nil},
			{"select k from t where g = -case when k < 4 then -1 end order by k", nil},
			{"select k from t where k in (-case when 1 = 1 then -6 end, 2) order by k", nil},
		} {
			d.run(c.src, c.args...).ok()
		}
	})

	t.Run("should give the rows of a choice in the order of ORDER BY", func(t *testing.T) {
		d := newDuo(t, 0, caseSetUp...)
		a := d.run("select k, coalesce(g, 9) as n from t order by n desc, k").got
		is.Equal(t, "2,9 6,9 5,2 1,1 4,1 3,0", strings.Join(a.rows, " "))
		b := d.run("select k, case when g = 1 then 0 else 1 end as n from t order by n, k desc limit 3").got
		is.Equal(t, "4,0 1,0 6,1", strings.Join(b.rows, " "))
	})

	t.Run("should write SQLite's values in an update, a delete, and an upsert", func(t *testing.T) {
		d := newDuo(t, 0, caseSetUp...)
		for _, c := range []query{
			{"update t set g = coalesce(g, 0)", nil},
			{"update t set h = case when h > 20 then h - 20 else h end, s = nullif(s, 'a') where k <= 4", nil},
			{"update t set g = iif(k > 2, null, g), r = coalesce(?, r, 0.25)", []any{nil}},
			{"update t set g = case k when 1 then 5 when 3 then 6 end where coalesce(g, 0) < 5", nil},
			{"update t set k = case when k > 3 then k + 10 else k end", nil},
			{"insert into t values (1, null, 5, 1.5, 'new', null) on conflict (k) do update set g = coalesce(excluded.g, g), h = case when excluded.h > h then excluded.h else h end, s = ifnull(s, excluded.s)", nil},
			{"insert into t values (2, 3, 500, null, null, null) on conflict (k) do update set g = coalesce(excluded.g, g), h = iif(excluded.h > h, excluded.h, h) where coalesce(g, 0) <> 3", nil},
			{"insert into t values (2, 4, 1, null, null, null) on conflict (k) do update set g = nullif(excluded.g, 4) where coalesce(g, 0) = 3", nil},
			{"insert into t values (99, 4, 1, null, null, null) on conflict (k) do update set g = 1 / (1 - coalesce(excluded.g, 1))", nil},
			// A condition of several without a column, beside operands with one.
			{"insert into t values (2, 5, 1, null, null, null) on conflict (k) do update set g = case when 1 = 1 and ? = 2 then excluded.g else g end", []any{int64(2)}},
			{"insert into t values (2, 6, 1, null, null, null) on conflict (k) do update set g = excluded.g where iif(1 = 1 and 2 = 2, 1, g) = 1", nil},
			{"insert into t values (2, 7, 1, null, null, null) on conflict (k) do update set g = iif(1 = 2 and 1 / (1 - 1) = 2, excluded.g, -g)", nil},
			{"update t set h = -case when g = 1 then -2 else -3 end where k = 1", nil},
			{"delete from t where case when g is null then 1 else 0 end = 1 and k > 3", nil},
			{"delete from t where coalesce(g, 0) = 100", nil},
		} {
			d.run(c.src, c.args...).ok()
			d.same()
		}
		// SET computes no operand that is not taken, and the row stays where one that is taken fails.
		a := d.i.exec("update t set h = case when k = 1 then 1 / (k - 1) else h end")
		is.Equal(t, "s4ql: division by zero in / (at offset 38)", a.message)
		d.run("update t set h = case when k = 77 then 1 / (k - 77) else h end").ok()
		d.same()
		d.run("update t set h = nullif(k, 1)").is("19/1299: NOT NULL constraint failed: t.h")
		d.same()
	})

	t.Run("should give a column that an insert leaves out SQLite's value of a default that chooses, also after a restart with an empty cache", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table d (k int primary key, a int default (coalesce(null, 7)), b text default (case when 1 < 2 then 'x' || 'y' else 'z' end), c real default (nullif(1.5, 1.5)), "+
				"e int not null default (iif(2 in (1, 2) and nullif(1, 2) = 1, 3, 4)), f blob default (case 'a' when null then x'01' when 'a' then x'02' end), g int default (ifnull(nullif(1, 1), 9)), h int default (if(1 = 2, 1 / (1 - 1), 5)), i int default (-case when 1 = 1 then 6 end)) strict, without rowid",
			"insert into d (k) values (1)",
			"insert into d (k, a, h) values (2, null, 0)",
			"insert into d (k, b) values (1, 'other') on conflict (k) do update set a = excluded.a + 1, b = coalesce(excluded.b, b)",
		)
		want := `1,8,"other",null,3,x'02',9,5,-6 2,null,"xy",null,3,x'02',9,0,-6`
		is.Equal(t, want, strings.Join(d.run("select * from d order by k").got.rows, " "))
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, strings.Join(d.run("select * from d order by k").got.rows, " "))
		d.run("insert into d (k) values (3)").ok()
		d.same()
	})

	t.Run("should fail an insert whose default fails in an operand that is taken, and one that gives NULL to a column that takes none", func(t *testing.T) {
		d := newDuo(t, 0, "create table d (k int primary key, a int not null default (nullif(1, 1)), b int default (coalesce(null, 1 / (1 - 1)))) strict, without rowid")
		d.run("insert into d (k, b) values (1, 2)").is("19/1299: NOT NULL constraint failed: d.a")
		a := d.i.exec("insert into d (k, a) values (1, 2)")
		is.Equal(t, "s4ql: division by zero in / in the DEFAULT of the column d.b", a.message)
		d.run("insert into d (k, a, b) values (1, 2, 3)").ok()
		d.same()
	})
}

// TestEngine_caseAccess checks that a choice around a column serves no lookup, and the same column beside
// one does.
func TestEngine_caseAccess(t *testing.T) {
	d := newDuo(t, 0, caseSetUp...)
	for _, c := range []struct{ src, index string }{
		{"select k from t where coalesce(g, 0) = 1", ""},
		{"select k from t where case when g = 1 then 1 else 0 end = 1", ""},
		{"select k from t where nullif(g, 5) = 1 and h > 0", ""},
		{"select k from t where g = coalesce(null, 1)", "t_g"},
		{"select k from t where g = case when 1 = 1 then 1 else 0 end and coalesce(h, 0) > 0", "t_g"},
	} {
		a := d.run(c.src).got
		is.Equal(t, "", a.err, c.src)
		is.Equal(t, c.index, a.access.Index, fmt.Sprintf("%v: %+v", c.src, *a.access))
	}
	a := d.run("select h from t where k = ifnull(?, 2)", nil).got
	is.True(t, a.access.Point != nil, fmt.Sprintf("%+v", *a.access))
	a = d.run("select h from t where ifnull(k, 2) = 2").got
	is.True(t, a.access.Point == nil, fmt.Sprintf("%+v", *a.access))
}

// TestEngine_caseAdvice follows what each refusal around CASE and its functions says to write, and
// compares the statement that it leads to with SQLite's answer to the one that was refused, where SQLite
// has one.
func TestEngine_caseAdvice(t *testing.T) {
	const oneType = "; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real"
	d := newDuo(t, 0, caseSetUp...)
	for _, c := range []struct {
		src, message, follows string
		args                  []any
	}{
		{src: "select k, coalesce(g = 1, 0) from t order by k",
			message: "condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 19)",
			follows: "select k, coalesce(case when g = 1 then 1 when g <> 1 then 0 end, 0) from t order by k"},
		{src: "select k, coalesce(g = 1 or h = 20, 5) from t order by k",
			message: "condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 19)",
			follows: "select k, coalesce(case when g = 1 then 1 when h = 20 then 1 when g <> 1 and h <> 20 then 0 end, 5) from t order by k"},
		{src: "select k, case when g = 1 or h = 20 then 'y' else 'n' end from t order by k",
			message: "OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN (at offset 26)",
			follows: "select k, case when g = 1 then 'y' when h = 20 then 'y' else 'n' end from t order by k"},
		{src: "select k, iif(not g = 1, 'y', 'n') from t order by k",
			message: "NOT in a condition of CASE or iif; write the opposite condition, such as <> for = (at offset 14)",
			follows: "select k, iif(g <> 1, 'y', 'n') from t order by k"},
		{src: "select k, iif(g between 1 and 2, 'y', 'n') from t order by k",
			message: "BETWEEN in a condition of CASE or iif; write >= and <= with AND (at offset 14)",
			follows: "select k, iif(g >= 1 and g <= 2, 'y', 'n') from t order by k"},
		{src: "select k, iif(g not between null and 0, 'y', 'n') from t order by k",
			message: "NOT BETWEEN in a condition of CASE or iif; write a WHEN with < and a WHEN with >, with the same THEN (at offset 14)",
			follows: "select k, case when g < null then 'y' when g > 0 then 'y' else 'n' end from t order by k"},
		{src: "select k, case when g then 'y' else 'n' end from t order by k",
			message: "condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 20)",
			follows: "select k, case when g <> 0 then 'y' else 'n' end from t order by k"},
		{src: "select k, case when g = 1 and true then 'y' when false then 'x' else 'n' end from t order by k",
			message: "TRUE or FALSE as a condition of CASE or iif; write 1 = 1 or 1 = 0, or \"true\" <> 0 for a column of that name (at offset 30)",
			follows: "select k, case when g = 1 and 1 = 1 then 'y' when 1 = 0 then 'x' else 'n' end from t order by k"},
		{src: "select k, case when r then 'y' else 'n' end from t order by k",
			message: "condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real (at offset 20)",
			follows: "select k, case when r <> 0.0 then 'y' else 'n' end from t order by k"},
		{src: "select k, case when 1 is null then 'y' when g = 1 then 'z' end from t order by k",
			message: "literal before IS in a condition of CASE or iif; write 1 = 1 if it is true, or 1 = 0 if it is false (at offset 20)",
			follows: "select k, case when 1 = 0 then 'y' when g = 1 then 'z' end from t order by k"},
		{src: "select k, iif(-1 is not null and g = 1, 'y', 'n') from t order by k",
			message: "literal before IS in a condition of CASE or iif; write 1 = 1 if it is true, or 1 = 0 if it is false (at offset 14)",
			follows: "select k, iif(1 = 1 and g = 1, 'y', 'n') from t order by k"},
		{src: "select k, case g when g > 1 then 'y' else 'n' end from t order by k",
			message: "condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 22)",
			follows: "select k, case g when case when g > 1 then 1 when g <= 1 then 0 end then 'y' else 'n' end from t order by k"},
		{src: "select k, case g > 0 when 0 then 'n' when 1 then 'y' end from t order by k",
			message: "condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END (at offset 15)",
			follows: "select k, case case when g > 0 then 1 when g <= 0 then 0 end when 0 then 'n' when 1 then 'y' end from t order by k"},
		{src: "select k, coalesce(g, (select max(n) from u)) from t order by k",
			message: "subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x (at offset 22)",
			follows: "select k, coalesce(g, v) from (select k, g, (select max(n) from u) as v from t) as x order by k"},
		{src: "select k from t where coalesce(r, 0) = 0.0 order by k",
			message: "a real literal compared with an expression of type integer or real" + oneType,
			follows: "select k from t where coalesce(r, 0.0) = 0.0 order by k"},
		{src: "select k from t where coalesce(r, 0) = null",
			message: "NULL compared with an expression of type integer or real" + oneType,
			follows: "select k from t where coalesce(r, 0.0) = null"},
		{src: "select k from t where coalesce(r, 0) not in (0.5, null)",
			message: "a real literal compared with an expression of type integer or real" + oneType,
			follows: "select k from t where coalesce(r, 0.0) not in (0.5, null)"},
		{src: "select k from t where null <> coalesce(s, h)",
			message: "NULL compared with an expression of type one of several" + oneType,
			follows: "select k from t where null <> coalesce(s, 'none')"},
		{src: "select k from t where null in (coalesce(1.5, 1), 2)",
			message: "an expression of type integer or real compared with NULL" + oneType,
			follows: "select k from t where null in (coalesce(1.5, 1.0), 2.0)"},
		{src: "delete from t where coalesce(r, 0) = null",
			message: "NULL compared with an expression of type integer or real" + oneType,
			follows: "delete from t where coalesce(r, 0.0) = null"},
		{src: "select k, coalesce(r, 0) as n from t order by n, k",
			message: "values of several types in ORDER BY" + oneType + " (at offset 10)",
			follows: "select k, coalesce(r, 0.0) as n from t order by n, k"},
		{src: "select distinct coalesce(r, 0) from t",
			message: "values of several types in DISTINCT" + oneType + " (at offset 16)",
			follows: "select distinct coalesce(r, 0.0) from t"},
		{src: "select distinct h, coalesce(r, 0) as n from t order by n desc, h limit 3",
			message: "values of several types in DISTINCT" + oneType + " (at offset 19)",
			follows: "select distinct h, coalesce(r, 0.0) as n from t order by n desc, h limit 3"},
		{src: "select count(*) from t group by coalesce(r, 0)",
			message: "values of several types in GROUP BY" + oneType + " (at offset 32)",
			follows: "select count(*) from t group by coalesce(r, 0.0)"},
		{src: "select max(coalesce(r, 0)) from t",
			message: "values of several types in max" + oneType + " (at offset 7)",
			follows: "select max(coalesce(r, 0.0)) from t"},
		{src: "select min(coalesce(s, h)) from t",
			message: "values of several types in min" + oneType + " (at offset 7)",
			follows: "select min(coalesce(s, 'none')) from t"},
		{src: "select sum(coalesce(g, s)) from t",
			message: "values of several types in sum" + oneType + " (at offset 7)",
			follows: "select sum(coalesce(g, 0)) from t"},
		{src: "update t set r = coalesce(r, 0)",
			message: "an expression of type integer or real for the column t.r of type REAL" + oneType,
			follows: "update t set r = coalesce(r, 0.0)"},
	} {
		a := d.i.execOrQuery(c.src, nil)
		is.Equal(t, "not supported", a.err, c.src)
		is.Equal(t, "s4ql: not supported: "+c.message, a.message, c.src)
		follow := d.run(c.follows, c.args...)
		follow.ok()
		if strings.HasPrefix(c.src, "select") && !strings.Contains(c.follows, "'none'") && !strings.Contains(c.follows, "coalesce(g, 0)") && !strings.Contains(c.src, "coalesce(r, 0)") {
			is.Equal(t, fmt.Sprint(d.o.run(t, c.src).rows), fmt.Sprint(follow.got.rows), c.src)
		}
	}
	is.Equal(t, "s4ql: not supported: an expression of type integer or real compared with argument 1, which is NULL"+oneType,
		d.i.execOrQuery("select k from t where ? = coalesce(1, 1.5)", []any{nil}).message)
	// A value of text that is NULL for its argument is text beside the others.
	for src, what := range map[string]string{"max(coalesce(lower(?), h))": "max", "min(ifnull(g + ?, 'a'))": "min", "sum(coalesce(lower(?), g))": "sum"} {
		a := d.i.execOrQuery("select "+src+" from t", []any{nil})
		is.Equal(t, "s4ql: not supported: values of several types in "+what+oneType+" (at offset 7)", a.message, src)
	}
	d.run("create table d (k int primary key, r real default (case when 1 = 1.0 then 1.0 else 2.0 end)) strict, without rowid").is("not supported")
	is.Equal(t, "s4ql: not supported: comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real (at offset 61)",
		d.i.exec("create table d (k int primary key, r real default (case when 1 = 1.0 then 1.0 else 2.0 end)) strict, without rowid").message)
	is.Equal(t, "s4ql: not supported: DEFAULT of values of several types; write every one with the type of the column, such as 0.0 instead of 0 for a REAL column (at offset 50)",
		d.i.exec("create table d (k int primary key, r real default (case when 1.0 = 1.0 then 1.0 else 2 end)) strict, without rowid").message)
	is.Equal(t, "s4ql: not supported: DEFAULT of values of several types; write every one with the type of the column, such as 0.0 instead of 0 for a REAL column (at offset 49)",
		d.i.exec("create table d (k int primary key, r int default (coalesce(null, 0, 1.0))) strict, without rowid").message)
	d.run("create table e (k int primary key, r int default (coalesce(null, 0, 1))) strict, without rowid").ok()
	d.run("create table d (k int primary key, r real default (case when 1.0 = 1.0 then 1.0 else 2.0 end)) strict, without rowid").ok()
	d.run("create table f (k int primary key, true int) strict, without rowid").ok()
	d.run("insert into f values (1, 0)").ok()
	d.run("insert into f values (2, 1)").ok()
	is.Equal(t, fmt.Sprint(d.o.run(t, "select k, iif(true, 1, 0) from f order by k").rows), fmt.Sprint(d.run(`select k, iif("true" <> 0, 1, 0) from f order by k`).got.rows))
	d.run("insert into d (k) values (1)").ok()
	d.same()
}
