package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestEngine_body(t *testing.T) {
	// same rows as SQLite gives for src, in the same order where the outermost select has an ORDER BY,
	// which must then be total.
	same := func(d *duo, src string) {
		r := d.run(src)
		r.ok()
		if strings.LastIndex(src, "order by") > strings.LastIndex(src, ")") {
			is.EqualSlice(t, d.o.run(t, src).rows, r.got.rows, src)
		}
	}

	t.Run("should give the rows of SQLite over a body that is merged", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"with x as (select * from p) select * from x",
			"select * from (select * from p) as x",
			"select * from (select * from p)",
			"select k from (select k, a from p) where a = 1",
			"with x as (select k, a from p where k > 2) select a, k from x where a = 1",
			"with x(b, c) as (select k, a from p where k > 2) select c, b from x where c = 1 and b < 7",
			"with x as (select k, a + 1 as w from p) select * from x where w = 2",
			"with x as (select k, a + 1 as w from p) select * from x where 2 = w",
			"with x as (select k, a + 1 as w from p) select * from x where w = k",
			"with x as (select k, a + 1 as w from p) select * from x where k = w",
			"with x as (select k, a + 1 as w from p) select * from x where w = w",
			"with x as (select k, a + 1 as w from p) select * from x where w is null",
			"with x as (select k, a from p) select * from x where a is not null",
			"with x as (select k, a from p) select * from x where a in (1, k, 7)",
			"with x as (select k, a + 1 as w from p) select * from x where w in (2, k)",
			"with x as (select k, a + 1 as w from p) select * from x where 3 in (w, k)",
			"with x as (select k, a from p) select k + a, x.k from x",
			"with x as (select k, a > 1 as w from p) select w, w is null from x where w = 1",
			"with x as (select k, a from p) select count(*), sum(a), min(k) from x",
			"with x as (select k, a + 1 as w from p) select w, count(*), max(k) from x group by w",
			"with x as (select k, a + 1 as w from p) select w * 2, count(*) from x group by w having w > 1",
			"with x as (select k, a as w, a as z from p) select w, z, count(*) from x group by w, z",
			"with x as (select k, a + 1 as w from p) select distinct w from x",
			"with x as (select k, 1 as one, 'a' as l from p) select * from x where k > 3",
			"with x as (select k, exists (select * from c) as e from p) select e, e, k from x",
			"with x as (select k, exists (select * from c) as e, exists (select * from e) as f from p) select k, f from x",
			"with x as (select k, exists (select * from c) as e from p) select exists (select * from e), e from x",
			"with x as (select k from p where a = (select n from one)) select k from x where k > (select n from one) and exists (select * from c)",
			"with x as (select p.k, c.v from p join c on c.p = p.k) select * from x where v = 'x'",
			"with x as (select p.k, c.v, c.k as ck from p left join c on c.p = p.k) select * from x where v is null",
			"with x as (select p.k, c.v, c.k from p left join c on c.p = p.k) select * from x",
			"with x as (select p.k, c.v, q.a from p join c on c.p = p.k left join p as q on q.k = c.k and q.a > 1 where p.a = 1) select * from x where v = 'x' and a is null",
			"with x as (select p.k, c.v, q.a from p left join c on c.p = p.k join p as q on q.k = p.k and q.a > 1) select k, v from x where v is null or a = 2 order by k",
			"with x as (select p.k, c.k as ck, q.k as qk, c.v from p left join c on c.p = p.k left join p as q on q.k = c.k) select v, count(distinct qk), count(*) from x group by v order by v",
			"with x as (select p.k, c.k as ck, q.k as qk, q.s from p join c on c.p = p.k left join p as q on q.a = p.a and q.k > c.k) select s, k from x order by k desc, ck, qk limit 3",
			"with x as (select * from p join c on c.p = p.k join one on one.n = p.a) select distinct a, v from x where n = 1",
			"with x as (select * from p left join c on c.p = p.k) select k, \"k:1\", v from x",
			"with x as (select k, a from p), y as (select k + 1 as m, a from x where k > 1) select m, a from y where m < 7",
			"with x as (select k from p), k as (select 1) select * from x",
			"select x.k, x.* from (select k, a from p) as x where x.a = 1",
			"select K from (select k from p)",
			"select k from (select K from p)",
			"select * from (select K, a + 1, a as \"true\" from p)",
			"select \"a + 1\" from (select a + 1 from p)",
		} {
			same(d, src)
		}
	})

	t.Run("should give the rows of SQLite over a body that is streamed", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, src := range []string{
			"with x as (select a, count(*) as n from p group by a) select * from x",
			"with x as (select a, count(*) as n from p group by a) select * from x where n > 1",
			"with x as (select a, count(*) as n from p group by a) select n, a from x where a = 1 order by n desc",
			"with x as (select a, count(*) as n from p group by a) select n + 1 as m from x order by m desc",
			"with x as (select a, count(*) as n from p group by a) select a from x order by n desc, a limit 2",
			"with x as (select a, count(*) as n from p group by a) select n, count(*), sum(a) from x group by n order by n",
			"with x as (select a, count(*) as n from p group by a) select max(n), avg(a) from x",
			"with x as (select a, count(*) as n from p group by a) select distinct n from x",
			"with x as (select a, count(*) as n from p group by a) select distinct n, a > 1 as b from x order by n desc, b",
			"with x as (select distinct a, s from p) select a, count(*) from x group by a having count(*) > 1",
			"with x as (select distinct a, s from p) select s from x where a = 2 order by s",
			"with x as (select k, a from p order by k limit 3) select * from x where a = 1",
			"with x as (select k, a from p order by k limit 3) select * from x order by k desc",
			"with x as (select k, a from p order by a desc, k limit 4) select count(*), min(k), max(a) from x",
			"with x as (select k, a from p order by k desc limit 3) select k from x order by k limit 1",
			"with x as (select max(k) as k from p) select k + 1, k from x",
			"with x as (select max(k) as k from p) select k from x order by k limit 1",
			"with x as (select 1 as a, 'b' as b) select b, a, a + 1 from x where a = 1",
			"with x as (select 1 as a) select a from x limit 1",
			"with x as (select k, 1 as one from p) select one, count(*) from x group by one",
			"with x as (select k, 1 as one from p) select * from x where one = 1 and k = 2",
			"with x as (select k, a > 1 as w from p) select w + 1 as z from x order by z",
			"with x as (select k, a from p order by k limit 5), y as (select a, count(*) as n from x where k > 1 group by a) select * from y where n = 1",
			"with x as (select a, count(*) as n from p group by a), y as (select a + 1 as b, n from x where n > 1) select b, n from y where b > 1 order by b",
			"with x as (select p.k, count(c.k) as n from p left join c on c.p = p.k group by p.k) select * from x where n = 0 order by k",
			"with x as (select p.k, c.v from p left join c on c.p = p.k order by p.k, c.k limit 3) select * from x where v is null",
			"with x as (select p.k, c.v, q.a from p left join c on c.p = p.k left join p as q on q.k = c.k order by p.k, c.k, q.k limit 4) select * from x where a is null",
			"with x as (select p.a, count(c.k) as n, max(q.k) as m from p left join c on c.p = p.k left join p as q on q.k = c.k group by p.a) select n, m from x where a = 1 or n = 0 order by a",
			"with x as (select distinct c.v, q.a from p join c on c.p = p.k join p as q on q.k = p.k) select count(distinct a), v from x group by v order by v",
			"with x as (select a, count(*) as n from p group by a) select * from x where n > (select n from one) and exists (select * from c)",
			"with x as (select a, sum(r) as r, min(s) as s, max(b) as b from p group by a) select * from x where s = 'x'",
			"with x as (select a, sum(r) as r, min(s) as s, max(b) as b from p group by a) select r, lower(s), hex(b), a from x order by r desc, a",
			"with x as (select k from p order by k limit 0) select count(*), max(k) from x",
			"with x as (select k from p order by k limit 0) select * from x",
			"with x as (select a, count(*) as n from p group by a) select * from x where 1 = 2",
			"with x as (select a, count(*) as n from p group by a) select a from x order by a limit 0",
			"with x(k, n) as (select a, count(*) from p group by a) select n, k from x order by k desc limit 2",
			"with x as (select a as g, count(*) from p group by a) select \"count(*)\", g from x",
			"with x as (select k as a, 1 as a from p), y as (select \"a:1\" as v from x) select v + 1 from y",
			"with x as (select k as a, a > 1 as a from p), y as (select \"a:1\" as v from x) select v + 1 from y",
			"select \":2\" from (select 1 as \":1\", 2 as \":1\", 3 as \":2\")",
			"select * from (select 1 as \":\", 2 as \":\", 3 as \"::1\", 4 as \"1\", 5 as \"1\")",
			"with x as (select count(*) as c, max(k) as d, min(null) as m from p) select m, c from x where m = 1",
			"with x as (select a, count(*) as c, max(k) as d, min(null) as m from p group by a) select c, m + 1 as z from x where d > 1",
			"select distinct 1 from (select k from p order by k limit 2) as x limit 1",
		} {
			same(d, src)
		}
	})
}

// TestEngine_bodyForms runs OR, CASE and its functions, and count(distinct x) in a body and around one.
func TestEngine_bodyLike(t *testing.T) {
	d := newDuo(t, 0,
		"create table m (a int not null, v text, b text, w int, e text, primary key (b, a)) strict, without rowid",
		"create table s (k int primary key, m text, n int) strict, without rowid",
		"insert into m values (1, 'px', 'x', 1, '!'), (2, 'Q_', 'x', 2, null), (3, null, 'x', 1, '!'), (1, 'r%', 'y', null, '%'), (2, 'xy', 'y', 5, 'x')",
		"insert into s values (1, 'x', 1), (2, 'X%', 2), (3, 'y', 2), (4, null, 9)")
	for _, src := range []string{
		"select a, v from (select a, v from m) where v like 'P%' order by a",
		"select a, v from (select a, v from m) where v not like 'p%'",
		"with c(k, t) as (select a, lower(v) from m) select k from c where t like 'q%'",
		"with c as (select v, b as p from m) select v from c where v like p || '%'",
		"with c as (select v, e, b from m where b = 'y') select v from c where v like '%x' escape e or b like 'y'",
		"with c as (select v from m where v like '_!%' escape '!') select v from c",
		"with c as (select a, v like '%x%' as t from m) select * from c",
		"with c as (select a, v like '%x%' as t from m) select a from c where t = 1",
		"with c as (select a, v not like '%x%' as t from m) select a from c where t is null",
		"with c as (select a, v like '%x%' as t from m) select a from c where t like '1'",
		"with c as (select a, v like '%x%' as t from m) select t, count(*) from c group by t order by t",
		"with c as (select a, v like '%x%' as t from m) select t + 1 from c where a = 1",
		"with c as (select b, v from m order by b, a limit 0) select b from c where v like '%'",
		"with c as (select b, count(*) as n, max(v) as t from m group by b) select b, t from c where t like 'x%' or n like '3'",
		"with c as (select a, v, b, w from m where v like '%x%') select b, w from c where w in (select n from s where m like 'x%') order by 1, w",
		"with c as (select a, v, b from m) select b as q, count(*) from c where v like '%' and b in (select m from s where m not like '_%\\%' escape '\\') group by q having max(v) like '%y' order by 1",
	} {
		t.Run("should give the rows of SQLite for "+src, func(t *testing.T) {
			d.draws(strings.LastIndex(src, "order by") > strings.LastIndex(src, ")"), src)
		})
	}
	t.Run("should give the errors of LIKE as SQLite does through a merged body", func(t *testing.T) {
		const q = "with c as (select v, b from m) select v from c where v like b escape 'ab'"
		want := d.o.runAsWritten(t, q)
		got := d.i.query(q)
		is.True(t, want.err != "")
		is.Equal(t, want.err, got.err, got.message)
	})
}

func TestEngine_bodyForms(t *testing.T) {
	for _, tc := range []struct {
		src    string
		merged bool
	}{
		// An OR stays one condition beside those of the select.
		{"select k from (select k, a from p where a = 1 or k = 4) as x where k > 1", true},
		{"select k from (select k, a from p where k > 2) as x where a = 2 or k = 6", true},
		{"select k from (select k, a from p where a = 1 or k = 4) as x where k = 1 or k = 4 or k = 5", true},
		{"select k from (select k, a from p where k > 1 and (a = 2 or s = 'x')) as x where (k = 2 or a = 2) and k < 7", true},
		{"select k from (select k, a + 1 as w from p) as x where w = 2 or w is null and k = 5", true},
		{"select k from (select k from p where k in (1, 2) or exists (select * from c where k = 99)) as x where k = 2 or k = (select max(n) from one)", true},
		{"select k from (select k from p where k = (select max(p) from c) or k = 9) as x where k = (select min(n) from one) or exists (select * from c where k = 3)", true},
		{"select k from (select p.k, c.v from p join c on c.p = p.k and (c.v = 'x' or p.a = 2)) as x where v = 'z' or k = 1", true},
		{"select k from (select p.k, c.v from p left join c on c.p = p.k and (c.v = 'x' or p.a = 2) where p.a = 1 or c.v = 'z') as x where v is null or k = 4", true},
		{"select k from (select k from (select k, a from p where a = 1 or a = 2) as x where k = 1 or k = 7) as y where k > 1 or k = 0", true},
		{"select count(*), sum(k) from (select k, a from p where a = 1 or k = 4) as x where k = 1 or k = 4", true},
		{"select distinct a from (select k, a from p where a = 1 or k = 4) as x where k = 1 or k = 4", true},
		{"select k from (select k, a > 1 as w from p) as x where w = 1 or k = 1", false},
		{"select k from (select k, 1 as one from p) as x where k = 2 or one = 2", false},
		{"select k from (select k, a from p where a = 1 or k = 4 order by k limit 3) as x where k = 1 or a = 2", false},
		{"select a from (select a, count(*) as n from p where k > 1 or s = 'x' group by a) as x where n = 1 or a = 1", false},
		{"select a, n from (select a, count(*) as n from p group by a having count(*) > 1 or a = 2) as x where n = 3 or a is null", false},

		// A CASE is an expression as any other.
		{"select k, w from (select k, coalesce(a, 0) as w from p) as x where w = 0", true},
		{"select k, w from (select k, case when a = 1 and k > 1 then 'one' when k = 4 then 'one' else s end as w from p) as x where w = 'one'", true},
		{"select k, case when w = 2 then 'two' when w is null then 'none' end from (select k, a as w from p) as x", true},
		{"select k, coalesce(w, k) + 1 as z from (select k, nullif(a, 1) as w from p) as x order by z, k", true},
		{"select w, count(*) from (select case a when 1 then 'x' else 'y' end as w from p) as x group by w", true},
		{"select distinct w from (select iif(a = 1, k, null) as w from p) as x", true},
		{"select sum(w) from (select coalesce(r, 0.5) as w from p) as x", true},
		{"select k from (select k, a > 1 as w from p) as x where case when w = 1 then 1 else 0 end = 1", false},
		{"select case when w = 1 then k else 0 end from (select k, a > 1 as w from p) as x", false},
		{"select k from (select k, coalesce(null, 1) as w from p) as x where w = 1", false},
		{"select k, coalesce(n, 0) from (select a as k, sum(a) as n from p group by a) as x", false},
		{"select w, k from (select k, coalesce(a, 0) as w from p order by k limit 4) as x where w = 0 or w = 1", false},

		{"select count(distinct a) from (select a, k from p where k > 1) as x", true},
		{"select a, count(distinct w) from (select a, lower(s) as w from p) as x group by a", true},
		{"select count(distinct w) from (select a > 1 as w from p) as x", true},
		{"select count(distinct one) from (select 1 as one, k from p) as x", false},
		{"select n from (select count(distinct a) as n from p) as x where n = 2", false},
		{"select a, n from (select a, count(distinct s) as n from p group by a) as x where n = 1 or n = 0", false},
		{"select count(distinct n) from (select a, count(distinct s) as n from p group by a) as x", false},
		{"select count(distinct a) from (select a, k from p order by k limit 4) as x", false},
	} {
		t.Run(tc.src, func(t *testing.T) {
			d := distinctDuo(t, 0)
			r := d.run(tc.src)
			r.ok()
			s, err := stmt.Check(tc.src)
			is.NotError(t, err)
			is.Equal(t, tc.merged, engine.NewPlan(s).(*engine.Query).Body.Merged)
			if strings.Contains(tc.src, "order by z") {
				is.EqualSlice(t, d.o.run(t, tc.src).rows, r.got.rows)
			}
		})
	}
}

// TestEngine_bodySeveralTypes reads a column of a body whose values are of several types, which no table has.
func TestEngine_bodySeveralTypes(t *testing.T) {
	const oneType = "; write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real"
	bodies := []struct{ name, src string }{
		{"merged", "(select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p) as x"},
		{"streamed", "(select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p order by k limit 6) as x"},
	}
	for _, body := range bodies {
		t.Run("should give the values as SQLite does over a body that is "+body.name, func(t *testing.T) {
			d := distinctDuo(t, 0)
			for _, src := range []string{
				"select n, m, k from BODY order by k", "select * from BODY order by k", "select n + 1, -n, n * k from BODY order by k", "select n + 0.5 as z, k from BODY order by z, k",
				"select k from BODY where n is null order by k", "select k from BODY where n is not null and m is not null order by k", "select k from BODY where n is null or k = 1 order by k",
				"select k, coalesce(n, 'none'), case when k > 2 then m else n end from BODY order by k",
				"select sum(n), avg(n), count(n), count(m) from BODY", "select i, count(n), sum(n) from BODY group by i order by i",
				"with y as (select k, n, m from BODY) select n, m from y order by k",
			} {
				src = strings.ReplaceAll(src, "BODY", body.src)
				r := d.run(src)
				r.ok()
				is.EqualSlice(t, d.o.run(t, src).rows, r.got.rows, src)
			}
		})
		t.Run("should refuse to compare or order the values over a body that is "+body.name, func(t *testing.T) {
			d := distinctDuo(t, 0)
			for _, tc := range []struct{ src, message string }{
				{"select k from BODY where n = 1", "an integer literal compared with the column x.n of type integer or real" + oneType},
				{"select k from BODY where 1.5 < n", "a real literal compared with the column x.n of type integer or real" + oneType},
				{"select k from BODY where m = 'x'", "a string literal compared with the column x.m of type one of several" + oneType},
				{"select k from BODY where k = 1 or n = 1", "an integer literal compared with the column x.n of type integer or real" + oneType},
				{"select k from BODY where n = n", "the column x.n of type integer or real compared with the column x.n of type integer or real" + oneType},
				{"select k from BODY where i = n", "the column x.n of type integer or real compared with the column x.i of type INTEGER" + oneType},
				{"select k from BODY where n in (1, 2)", "an integer literal compared with the column x.n of type integer or real" + oneType},
				{"select k, n from BODY order by n, k", "values of several types in ORDER BY" + oneType},
				{"select k, m as z from BODY order by z, k", "values of several types in ORDER BY" + oneType},
				{"select distinct n from BODY", "values of several types in DISTINCT" + oneType},
				{"select n, count(*) from BODY group by n", "values of several types in GROUP BY" + oneType},
				{"select max(n) from BODY", "values of several types in max" + oneType},
				{"select sum(m) from BODY", "values of several types in sum" + oneType},
				{"select m + 1 from BODY", "column of values of several types in arithmetic" + oneType},
				{"select case when m = 'x' then 1 end from BODY", "values of several types compared with text" + oneType},
			} {
				src := strings.ReplaceAll(tc.src, "BODY", body.src)
				got := d.i.query(src)
				message, _, _ := strings.Cut(got.message, " (at offset")
				is.Equal(t, "s4ql: not supported: "+tc.message, message, src)
				is.Equal(t, "", d.o.run(t, src).err, src)
			}
		})
	}
}

func TestEngine_bodyErrors(t *testing.T) {
	d := distinctDuo(t, 0)
	for _, tc := range []struct{ name, src, message string }{
		{"should name a table of the body before a name of it", "with x as (select z from nope) select y from x", "no such table: nope"},
		{"should name a table of a subquery of the select before a name of the body", "with x as (select z from p) select y from x where k = (select k from nope)", "no such table: nope"},
		{"should name a column of the body before one of the select", "with x as (select z from p) select y from x", "no such column: z"},
		{"should name a column of the select that the body does not show", "with x as (select k from p) select a from x", "no such column: a"},
		{"should name a column by the name that a list gives it", "with x(b) as (select k from p) select k from x", "no such column: k"},
		{"should not find the name of the body under an alias", "with x as (select k from p) select x.k from x as y", "no such column: x.k"},
		{"should not find a table of the body", "select p.k from (select k from p) as x", "no such column: p.k"},
		{"should find no rowid", "with x as (select k from p) select rowid from x", "no such column: rowid"},
		{"should not give the body the columns of the select around it", "select k from (select a from p where x.k = 1) as x", "no such column: x.k"},
		{"should name the table of a * that the select does not have", "with x as (select k from p) select y.* from x", "no such table: y"},
		{"should count the names of a list", "with x(a, b) as (select k from p) select a from x", "table x has 1 values for 2 columns"},
		{"should count the names of a list before the names of the body", "with x(a, b) as (select z from p) select a from x", "table x has 1 values for 2 columns"},
		{"should count the names of a list after the tables of the body", "with x(a, b) as (select k from nope) select a from x", "no such table: nope"},
		{"should count the columns of a *", "with x(a) as (select * from p) select a from x", "table x has 5 values for 1 columns"},
		{"should refuse a name twice in one WITH", "with x as (select k from p), X as (select 1) select k from x", "duplicate WITH table name: X"},
		{"should refuse a name twice before a table that is not there", "with x as (select k from nope), x as (select 1) select k from nope", "duplicate WITH table name: x"},
		{"should refuse a CTE that reads itself", "with x as (select * from x) select * from x", "circular reference: x"},
		{"should refuse a name twice around a subquery with clauses after it", "with x as (select 1), x as (select 2) select k from (select 3 as k) as y where k = 3 order by k limit 1", "duplicate WITH table name: x"},
		{"should refuse a circle inside a subquery with a condition", "with x as (select * from x) select * from (select * from x) where 1 = 1", "circular reference: x"},
		{"should refuse a circle of CTEs", "with x as (select * from y), y as (select * from x) select * from y", "circular reference: y"},
		{"should name an ambiguous column of a join in the body", "select k from (select p.k from p join c on c.p = p.k where k = 1) as x", "ambiguous column name: k"},
		{"should refuse an aggregate in the WHERE of the body", "select k from (select k from p where k = sum(1)) as x", "misuse of aggregate function sum()"},
		{"should not find the later CTE of an earlier one by a column", "with x as (select k from p), y as (select k as z from x) select k from y", "no such column: k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// [duo.run] compares the code, the message, and the offset with SQLite's.
			r := (&duo{t: t, i: d.i, o: d.o}).run(tc.src)
			r.is("1/1: " + tc.message)
		})
	}

	t.Run("should give no error for the names of a CTE that nothing reads", func(t *testing.T) {
		for _, src := range []string{
			"with x as (select k from p), y as (select z from nope) select k from x",
			"with p2 as (select z from nope) select k from p",
			"with x as (select k from nope) select 1",
		} {
			d.run(src).ok()
		}
	})

	t.Run("should count the arguments of a CTE that nothing reads", func(t *testing.T) {
		const src = "with x as (select k from p where a = ?), y as (select k from p where k = ?) select k from y where k < ?"
		d.run(src, 7, 2, 9).ok()
		_, err := d.i.c.Query(t.Context(), src)
		is.Error(t, engine.ErrArguments, err)
		d.run("with u as (with q as (select ? as z) select z from q) select k from p where k = ?", 7, 2).ok()
		d.run("with x as (select k from p where k = ?), x as (select 2) select * from x", 1).is("1/1: duplicate WITH table name: x")
		d.run("with x as (select * from x where 1 = ?) select * from (select * from x where ? = 1) as y where k = ?", 1, 2, 3).is("1/1: circular reference: x")
	})

	t.Run("should measure the arguments of a CTE that nothing reads", func(t *testing.T) {
		d := distinctDuo(t, 1000)
		long := strings.Repeat("x", 1001)
		d.run("with x as (select k from p where s = ?), y as (select k from p) select k from y", long).is("18/18: string or blob too big")
		d.run("with x as (select k from p where s = ?) select k from p", long).is("18/18: string or blob too big")
		d.run("with x as (select k from p where s = ?) select 1", long).is("18/18: string or blob too big")
		d.run("with x as (select k from p where s = ?) select z from p", long).is("1/1: no such column: z")
		d.run("select k from (select k from p where s = ?) as x", long).is("18/18: string or blob too big")
	})
}

// TestEngine_bodyEvaluation has the errors of the rows, whose place SQLite shares where the error is one
// of its own: a text over the limit on the length of a value.
func TestEngine_bodyEvaluation(t *testing.T) {
	setup := func(t *testing.T) *duo {
		return newDuo(t, 1000, "create table t (k int primary key, a int, s text) strict, without rowid",
			"insert into t values (1, 1, 'a')", "insert into t values (2, 2, '"+strings.Repeat("b", 400)+"')", "insert into t values (3, 1, 'c')")
	}
	const tooBig = "18/18: string or blob too big"
	for _, tc := range []struct{ name, src, err string }{
		{"should compute an expression of a merged body only where the select names it", "select k from (select k, s || s || s as w from t) as x", ""},
		{"should compute an expression of a merged body that the select names", "select k, w from (select k, s || s || s as w from t) as x", tooBig},
		{"should test the conditions of a merged body before those of the select", "select k from (select k, s from t where a = 1) as x where s || s || s <> ''", ""},
		{"should compute every column of a streamed body", "select n from (select a, count(*) as n, max(s || s || s) as w from t group by a) as x", tooBig},
		{"should not run a body for LIMIT 0", "select w from (select k, s || s || s as w from t order by k limit 3) as x order by k limit 0", ""},
		{"should not run a body behind a false constant", "select w from (select k, s || s || s as w from t order by k limit 3) as x where 1 = 2", ""},
		{"should run a body behind a false condition with a subquery", "select w from (select k, s || s || s as w from t order by k limit 3) as x where (select count(*) from t) = 9", tooBig},
		{"should run a body behind a subquery that is not NULL", "select count(w) from (select k, s || s || s as w from t order by k limit 3) as x where (select max(k) from t where k = 9) is not null", tooBig},
		{"should run a body behind an EXISTS that finds nothing, under GROUP BY", "select n, count(*) from (select count(*) as n, max(s || s || s) as w from t) as x where exists (select * from t where a = 9) group by n", tooBig},
		{"should run a body behind an EXISTS that finds nothing, under DISTINCT", "select distinct n from (select count(*) as n, max(s || s || s) as w from t) as x where exists (select * from t where a = 9)", tooBig},
		{"should run a body behind a comparison with NULL", "select w from (select k, s || s || s as w from t order by k limit 3) as x where w = null", tooBig},
	} {
		t.Run(tc.name, func(t *testing.T) { setup(t).run(tc.src).is(tc.err) })
	}

	t.Run("should give the rows before the row of a streamed body that fails", func(t *testing.T) {
		d := setup(t)
		got := d.i.query("select k, w from (select k, 10 / (k - 2) as w from t order by k limit 3) as x")
		is.Equal(t, "evaluation error", got.err)
		is.EqualSlice(t, []string{"1,-10"}, got.before)
		// Its error is before that of the select around it for the same row.
		got = d.i.query("select 1 / (k - 2) from (select k, k / (k - 2) as w from t order by k limit 3) as x")
		is.True(t, strings.Contains(got.message, "(at offset 35)"), got.message)
	})

	t.Run("should read a streamed body whole for the ORDER BY of the select, also where the body has that order", func(t *testing.T) {
		d := setup(t)
		const src = "select w from (select k, s || s || s as w from t order by k limit 3) as x order by k limit 1"
		is.Equal(t, tooBig, d.i.query(src).err)
		// SQLite leaves out the sort, and stops before the row that fails.
		is.Equal(t, "", d.o.run(t, src).err)
	})

	t.Run("should run a body behind an EXISTS that finds nothing, also where SQLite reads the table of the EXISTS first", func(t *testing.T) {
		d := setup(t)
		const src = "select w from (select k, s || s || s as w from t order by k limit 3) as x where exists (select * from t where k = 9)"
		is.Equal(t, tooBig, d.i.query(src).err)
		is.Equal(t, "", d.o.run(t, src).err)
	})

	t.Run("should give the row of a DISTINCT of values alone with the first row of a streamed body", func(t *testing.T) {
		d := setup(t)
		const src = "select distinct 1 from (select k, s || s || s as w from t order by k limit 3) as x"
		d.run(src + " limit 1").ok()
		// SQLite reads the body whole for an ORDER BY.
		d.run("select distinct 1 as g from (select k, s || s || s as w from t order by k limit 3) as x where w <> 'q' order by g limit 1").is(tooBig)
		got := d.i.query(src)
		is.Equal(t, tooBig, got.err)
		is.EqualSlice(t, []string{"1"}, got.before)
	})

	t.Run("should compute the subqueries of a merged join in the order of the text", func(t *testing.T) {
		for _, join := range []string{"join", "left join"} {
			got := setup(t).i.query("select * from (select p.k from t as p " + join + " t as q on q.k = p.k and q.k = (select k from t) where p.k = (select sum(9223372036854775807) from t)) as x")
			is.True(t, strings.Contains(got.message, "more than one row"), got.message)
		}
	})

	t.Run("should refuse more than 999 sort keys before it computes a condition", func(t *testing.T) {
		var list, order []string
		for i := range 1000 {
			list, order = append(list, fmt.Sprintf("k + %d as c%[1]d", i)), append(order, fmt.Sprint("c", i))
		}
		got := setup(t).i.query("select " + strings.Join(list, ", ") + " from (select k from t order by k limit 2) as x where k = (select k from t) order by " + strings.Join(order, ", "))
		is.True(t, strings.Contains(got.message, "more than 999 sort keys over a CTE or a subquery in FROM"), got.message)
	})

	t.Run("should give the first error of a merged body in the order of the merged select", func(t *testing.T) {
		d := setup(t)
		got := d.i.query("select k from (select k, a from t where 1 / (k - 1) > 5) as x where 1 / (a - 1) > 5")
		is.True(t, strings.Contains(got.message, "(at offset 40)"), got.message)
	})
}

func TestEngine_bodyOrder(t *testing.T) {
	// unordered runs src in the drawn directions of the seed.
	unordered := func(t *testing.T, i *instance, seed uint64, src string) []string {
		t.Helper()
		i.e.SetSeed(seed)
		got := i.query(src)
		is.Equal(t, "", got.err, src+": "+got.message)
		return got.rows
	}
	d := distinctDuo(t, 0)

	t.Run("should give the rows of a merged body in the order of the merged select", func(t *testing.T) {
		for _, tc := range []struct{ src, merged string }{
			{"select * from (select k, a from p) as x", "select k, a from p"},
			{"with x as (select k, a from p where a = 1) select k from x where k > 1", "select k from p where a = 1 and k > 1"},
			{"with x as (select k, a + 1 as w from p) select w, k from x order by w", "select a + 1 as w, k from p order by w"},
			{"with x as (select k, a + 1 as w from p) select k from x order by w desc", "select k, a + 1 as w from p order by w desc"},
			{"with x as (select a, b from p) select distinct b, a from x order by a", "select distinct b, a from p order by a"},
			{"with x as (select a, s from p) select s, count(*) from x group by s", "select s, count(*) from p group by s"},
			{"with x as (select p.k, c.v from p join c on c.p = p.k) select * from x", "select p.k, c.v from p join c on c.p = p.k"},
			{"with x as (select p.k, c.k as c, q.k as q from p join c on c.p = p.k left join p as q on q.a = p.a) select * from x where q > 1", "select p.k, c.k, q.k from p join c on c.p = p.k left join p as q on q.a = p.a where q.k > 1"},
		} {
			seen := map[string]bool{}
			for seed := range uint64(12) {
				rows := unordered(t, d.i, seed, tc.src)
				want := unordered(t, d.i, seed, tc.merged)
				if strings.Contains(tc.src, "order by w desc") {
					for i, r := range want {
						want[i], _, _ = strings.Cut(r, ",")
					}
				}
				is.EqualSlice(t, want, rows, tc.src)
				seen[fmt.Sprint(rows)] = true
			}
			is.True(t, len(seen) > 1, "both directions are drawn: "+tc.src)
		}
	})

	t.Run("should give the rows of a streamed body in its own order", func(t *testing.T) {
		for _, tc := range []struct {
			body  string
			turns bool
		}{
			{"select k, a from p order by k desc limit 4", false},
			{"select a, count(*) as n from p group by a", true},
			{"select distinct a, s from p", true},
		} {
			seen := map[string]bool{}
			for seed := range uint64(12) {
				alone := unordered(t, d.i, seed, tc.body)
				is.EqualSlice(t, alone, unordered(t, d.i, seed, "select * from ("+tc.body+") as x"), tc.body)
				seen[fmt.Sprint(alone)] = true
			}
			is.Equal(t, tc.turns, len(seen) > 1, tc.body)
		}
	})

	t.Run("should keep rows that tie in the order of a streamed body", func(t *testing.T) {
		for seed := range uint64(4) {
			is.EqualSlice(t, []string{"7,2", "4,2", "6,1", "2,1", "1,1"},
				unordered(t, d.i, seed, "select k, a from (select k, a from p where a is not null order by k desc limit 9) as x order by a desc"))
		}
	})

	t.Run("should push no condition into a body that is streamed", func(t *testing.T) {
		for _, tc := range []struct{ src, want string }{
			{"select k from (select k, a from p order by k limit 3) as x where a = 2", "[]"},
			{"select a, n from (select a, count(*) as n from p group by a) as x where n = 3", "[1,3]"},
			{"select a from (select a, count(*) as n, min(k) as k from p group by a having count(*) > 2) as x where k > 1", "[]"},
			{"select k from (select k, a from p where a = 1 order by k limit 2) as x where k > 1", "[2]"},
		} {
			is.Equal(t, tc.want, fmt.Sprint(unordered(t, d.i, 1, tc.src)), tc.src)
			d.run(tc.src).ok()
		}
	})

	t.Run("should read a CTE by the names of its list and not by those of its select", func(t *testing.T) {
		is.EqualSlice(t, []string{"1,7", "1,6"}, unordered(t, d.i, 1, "with x(a, k) as (select k, a from p) select k - k + 1 as one, a from x where a > 5 and k > 0 order by a desc"))
	})

	t.Run("should shadow a table with a CTE, also for a later CTE", func(t *testing.T) {
		is.EqualSlice(t, []string{"10"}, unordered(t, d.i, 1, "with c as (select k * 10 as k from p where k = 1), y as (select k from c) select k from y"))
		d.run("with c as (select k * 10 as k from p where k = 1), y as (select k from c) select k from y").ok()
	})
}

func TestEngine_bodyAccess(t *testing.T) {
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
		{"should find a row of a merged body by the key", "with x as (select k, b from t where b = 1) select * from x where k = 2",
			map[string]string{"statement.bodies": "merged", "statement.access": "primary_key", "statement.rows_read": "1", "statement.rows": "1", "statement.bodies.rows": ""}},
		{"should find rows of a merged body by an index", "select k from (select k, a as g from t) as x where g = 2",
			map[string]string{"statement.bodies": "merged", "statement.table": "t", "statement.access": "index", "statement.index": "ta", "statement.rows_read": "2"}},
		{"should find rows through two merged bodies", "with x as (select k, a from t), y as (select k as i, a as g from x where k > 1) select i from y where g = 1",
			map[string]string{"statement.bodies": "merged,merged", "statement.table": "t", "statement.access": "index", "statement.rows_read": "1", "statement.rows": "1"}},
		{"should read a streamed body whole before the condition", "select a from (select a, count(*) as n from t group by a) as x where a = 2",
			map[string]string{"statement.bodies": "streamed", "statement.table": "t", "statement.access": "index", "statement.index": "ta", "statement.rows_read": "4", "statement.bodies.rows": "2", "statement.rows": "1", "statement.direction": ""}},
		{"should stop a streamed body at LIMIT", "select k from (select k, b from t order by k limit 3) as x where b = 1",
			map[string]string{"statement.bodies": "streamed", "statement.access": "full_scan", "statement.rows_read": "3", "statement.bodies.rows": "3", "statement.rows": "3", "statement.bodies.direction": ""}},
		{"should not start a body for LIMIT 0", "select k from (select k, b from t order by k limit 3) as x order by k limit 0",
			map[string]string{"statement.bodies": "streamed", "statement.table": "t", "statement.access": "none", "statement.rows_read": "0", "statement.bodies.rows": "0"}},
		{"should read a body for one that is merged into the next", "with x as (select k, a from t order by k limit 3), y as (select k, a from x where a = 1) select count(*) from y",
			map[string]string{"statement.bodies": "streamed,merged", "statement.access": "full_scan", "statement.rows_read": "3", "statement.bodies.rows": "3", "statement.rows": "1"}},
		{"should count the rows of every streamed body", "with x as (select k, a from t order by k limit 3), y as (select a, count(*) as n from x group by a) select a from y where n > 1",
			map[string]string{"statement.bodies": "streamed,streamed", "statement.rows_read": "3", "statement.bodies.rows": "5", "statement.rows": "1"}},
		{"should say how the join of a streamed body looks up", "select n from (select t.a, count(*) as n from t join u on u.t = t.k group by t.a) as x",
			map[string]string{"statement.bodies": "streamed", "statement.table": "t", "statement.join.table": "u", "statement.join.index": "ut", "statement.join.lookups": "4", "statement.bodies.rows": "1"}},
		{"should find a row of a merged join of three tables by the key", "select v from (select t.k, u.k as uk, v.b as v from t join u on u.t = t.k left join t as v on v.k = u.k) as x where k = 1",
			map[string]string{"statement.bodies": "merged", "statement.table": "t", "statement.access": "primary_key", "statement.join.kind": "inner,left", "statement.join.table": "u,t", "statement.join.table_lookups": "1,2", "statement.rows": "2"}},
		{"should not take the condition around a streamed join of three tables into it", "select v from (select t.k, v.b as v from t join u on u.t = t.k left join t as v on v.k = u.k order by t.k, u.k, v.k limit 9) as x where k = 2",
			map[string]string{"statement.bodies": "streamed", "statement.access": "full_scan", "statement.join.table_lookups": "4,2", "statement.bodies.rows": "2", "statement.rows": "0"}},
		{"should count the subqueries of every body", "select k from (select k from t where k > (select min(k) from u) order by k limit 2) as x where exists (select * from u where k = 3)",
			map[string]string{"statement.subqueries": "2", "statement.subqueries.found": "2", "statement.subqueries.access": "full_scan,primary_key"}},
		{"should have no access over a body without FROM", "select * from (select 1 as a) as x",
			map[string]string{"statement.bodies": "streamed", "statement.table": "", "statement.access": "", "statement.rows_read": "", "statement.bodies.rows": "1", "statement.rows": "1"}},
		{"should have nothing of bodies without one", "select k from t",
			map[string]string{"statement.bodies": "", "statement.bodies.rows": "", "statement.bodies.direction": ""}},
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

	t.Run("should say the direction that was drawn for each streamed body", func(t *testing.T) {
		seen := map[string]bool{}
		for seed := range uint64(12) {
			i.e.SetSeed(seed)
			got := i.query("select * from (select a, count(*) as n from t group by a) as x")
			ev, _ := h.last(t)
			direction := "forward"
			if got.rows[0] == "2,2" {
				direction = "backward"
			}
			is.Equal(t, direction, ev["statement.bodies.direction"])
			seen[direction] = true
		}
		is.Equal(t, 2, len(seen))
	})

	t.Run("should have an empty direction for each body that is not run", func(t *testing.T) {
		const q = "with w as (select distinct a from t), x as (select distinct a from w where a > 0), y as (select a, count(*) as n from x where 2 > 3 group by a) select a from y"
		seen := map[string]bool{}
		for seed := range uint64(12) {
			i.e.SetSeed(seed)
			is.Equal(t, "", i.query(q).err)
			ev, _ := h.last(t)
			is.Equal(t, "streamed,streamed,streamed", ev["statement.bodies"])
			seen[ev["statement.bodies.direction"]] = true
		}
		is.True(t, len(seen) == 2 && seen[",,forward"] && seen[",,backward"], fmt.Sprint(seen))
	})
}

// TestEngine_bodyDirectionBugs has the statements of two seeds of [TestSimulation] that found a planted bug by the
// direction of a body alone, since an index or the key delivers an order that no longer needs a sort.
func TestEngine_bodyDirectionBugs(t *testing.T) {
	setup := []string{
		"create table items (k int primary key, s text, g int, h int) strict, without rowid", "create index items_g on items (g)",
		"insert into items values (1, 'b', 2, 1)", "insert into items values (3, 'A', 2, 5)", "insert into items values (4, 'c', 3, 1)",
	}
	for _, tc := range []struct{ bug, q, trailing string }{
		// The condition pins the column of ORDER BY, so that a draw decides which of the rows that tie comes
		// first. Without it the index on g delivers the order.
		{"bodyConditionDropped", "with owners as (select k, g as s from items where g = 2 and h <> 0), x6 as (select distinct y4.s from owners as y4 order by s desc limit 2) select s * 3 as n7, count(*) as n8, avg(s) as k from x6 where s = null group by s * 3 order by count(*), s * 3 desc limit 3", ""},
		// The name k of the list is on lower(s), whose order takes a sort. By name it is on the key, which
		// delivers the order.
		{"bodyListByName", "with x4(n2, n3, k) as (select items.k, k as n2, lower(s) as n3 from items where 2 < items.k and (2 > 3 or g not in (1, 7))), x9 as (select count(*) as n8 from (select x4.n2, 2 as n6 from x4 where 2 > 3 order by x4.k, n2 desc limit 3) as q7) select n8 as k, n8 from x9 where (x9.n8 in (1, 2) or n8 = null and n8 <> n8 or n8 <> 1) limit 2", ","},
	} {
		t.Run("should draw no direction for a body with the bug "+tc.bug+", and one without it", func(t *testing.T) {
			o := newOracle(t)
			for _, q := range setup {
				is.Equal(t, "", o.runAsWritten(t, q).err, q)
			}
			want := o.runAsWritten(t, tc.q)
			is.Equal(t, "", want.err)
			directions := func(bugs ...string) string {
				h := &events{}
				options := engine.Options{Logger: slog.New(h)}
				for _, bug := range bugs {
					options.Plant(bug)
				}
				i := newInstance(t, options)
				for _, q := range setup {
					is.Equal(t, "", i.exec(q).err, q)
				}
				seen := map[string]bool{}
				for seed := range uint64(12) {
					i.e.SetSeed(seed)
					is.Equal(t, want.String(), i.query(tc.q).String())
					ev, _ := h.last(t)
					seen[ev["statement.bodies.direction"]] = true
				}
				return strings.Join(slices.Sorted(maps.Keys(seen)), " ")
			}
			is.Equal(t, "backward"+tc.trailing+" forward"+tc.trailing, directions())
			is.Equal(t, "", directions(tc.bug))
		})
	}
}

func TestEngine_bodyTransaction(t *testing.T) {
	t.Run("should read the writes of its transaction through both kinds of body", func(t *testing.T) {
		d := distinctDuo(t, 0)
		is.NotError(t, d.i.c.Begin(t.Context()))
		is.Equal(t, "", d.i.exec("insert into p values (9, 9, null, null, null)").err)
		for _, src := range []string{
			"with x as (select k, a from p) select k from x where a = 9",
			"with x as (select a, max(k) as m from p group by a) select m from x where a = 9",
			"with x as (select k from p where a = (select max(a) from p) order by k limit 1) select k from x",
		} {
			got := d.i.query(src)
			is.Equal(t, "", got.err, src)
			is.EqualSlice(t, []string{"9"}, got.rows, src)
		}
		is.NotError(t, d.i.c.Rollback(t.Context()))
		is.Equal(t, 0, len(d.i.query("select k from (select k, a from p) as x where a = 9").rows))
	})
}

func TestEngine_bodySpool(t *testing.T) {
	const rows, limit = 300, 6000
	open := func(t *testing.T) *instance {
		t.Helper()
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = limit
		i.open(true, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, a int, s text) strict, without rowid").err)
		for k := range rows {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, %v, '%v')", k, (k*7)%5, strings.Repeat("x", 20))).err)
		}
		return i
	}

	t.Run("should keep nothing of the rows that a body streams", func(t *testing.T) {
		i := open(t)
		for _, q := range []string{
			"select count(*), sum(k) from (select k, s from t order by k limit 299) as x",
			"select k from (select k, s from t order by k limit 299) as x where k < 3",
			"select a, n from (select a, count(*) as n from t group by a) as x order by n, a",
		} {
			_, err := givenRows(t, i, q)
			is.NotError(t, err, q)
		}
	})

	t.Run("should charge the statement for the spools of the body and of the select", func(t *testing.T) {
		i := open(t)
		for _, q := range []string{
			"select a from (select k + 1 as a, count(*) as n from t group by k + 1) as x where n > 1",
			"select k from (select k, s from t order by k limit 299) as x order by s, k",
			"select distinct k + 1 from (select k from t order by k limit 299) as x",
		} {
			_, err := givenRows(t, i, q)
			is.Error(t, core.ErrSpoolLimit, err, q)
		}
	})
}

// TestEngine_bodyRefusals has the refusals of the engine and of the statement pass, and runs what each
// says to write instead, whose rows must be those that SQLite gives for the refused statement.
func TestEngine_bodyRefusals(t *testing.T) {
	const (
		ties     = "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; "
		argument = "give what it reads as arguments, as in k IN (?, ?)"
	)
	for _, tc := range []struct{ name, refused, message, follow string }{
		{"should name the key that the body does not show", "select a from (select a from p) as x order by a limit 2", ties + "add k to its list, and order by it too",
			"select a from (select a, k from p) as x order by a, k limit 2"},
		{"should name the key that the ORDER BY leaves out", "select a from (select a, k from p) as x order by a limit 3", ties + "order by k too",
			"select a from (select a, k from p) as x order by a, k limit 3"},
		{"should name the key by the name that the body gives it", "with x(b, c) as (select a, k from p) select b from x order by b limit 3", ties + "order by c too",
			"with x(b, c) as (select a, k from p) select b from x order by b, c limit 3"},
		{"should name the keys of both tables of a join", "select v from (select v from p join c on c.p = p.k) as x order by v limit 2", ties + "add p.k, c.k to its list, under a name of its own, and order by it too",
			"select v from (select v, p.k as pk, c.k as ck from p join c on c.p = p.k) as x order by v, pk, ck limit 2"},
		{"should name a grouping term that the body does not show", "select n from (select count(*) as n from p group by a) as x order by n limit 2", ties + "add a to its list, and order by it too",
			"select n from (select count(*) as n, a from p group by a) as x order by n, a limit 2"},
		{"should name a grouping term that the ORDER BY leaves out", "select n from (select count(*) as n, a from p group by a) as x order by n limit 2", ties + "order by a too",
			"select n from (select count(*) as n, a from p group by a) as x order by n, a limit 2"},
		{"should say to show an expression of GROUP BY", "select n from (select count(*) as n from p group by a + 1) as x order by n limit 2", ties + "add the expression of its GROUP BY to its list, and order by it too",
			"select n from (select count(*) as n, a + 1 as g from p group by a + 1) as x order by n, g limit 2"},
		{"should name the columns of a DISTINCT", "select a from (select distinct a, s from p) as x order by a limit 4", ties + "order by s too",
			"select a from (select distinct a, s from p) as x order by a, s limit 4"},
		{"should say to give a sixth column of one name an alias", "select k from (select k, a, a, a, a, a, a from p) as x where k = 1", "more than five columns of one name in a CTE or a subquery in FROM; give each an alias of its own",
			"select k from (select k, a, a, a, a, a, a as g from p) as x where k = 1"},
		{"should say to move an ORDER BY without LIMIT", "select k, a from (select k, a from p order by a desc, k) as x", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, and add its columns to the list of the body, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY",
			"select k, a from (select k, a from p) as x order by a desc, k"},
		{"should say to leave out RECURSIVE", "with recursive x as (select k from p) select k from x", "WITH RECURSIVE; leave out RECURSIVE where no CTE reads itself, and read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next",
			"with x as (select k from p) select k from x"},
		{"should say to leave out a hint", "with x as materialized (select k from p) select k from x", "MATERIALIZED; leave out the hint, which changes no row",
			"with x as (select k from p) select k from x"},
		{"should say to write SELECT for VALUES", "with x(a, b) as (values (1, 'x')) select b, a from x", "VALUES in a CTE or a subquery in FROM; write SELECT with the values of one row, without FROM",
			"with x(a, b) as (select 1, 'x') select b, a from x"},
		{"should name the keys of every table of a join", "select v from (select c.v from p left join c on c.p = p.k join p as q on q.k = p.k) as x order by v limit 2", ties + "add p.k, c.k, q.k to its list, under a name of its own, and order by it too",
			"select v from (select c.v, p.k as pk, c.k as ck, q.k as qk from p left join c on c.p = p.k join p as q on q.k = p.k) as x order by v, pk, ck, qk limit 2"},
		{"should refuse an ON of a body that names a later table, though the conditions of a merged join filter together", "select v from (select c.v, q.a from p join c on c.p = p.k and q.a = 1 join p as q on q.k = p.k) as x where a = 1", "ON that names q, a table after its join; move the condition into WHERE for the same rows",
			"select v from (select c.v, q.a from p join c on c.p = p.k join p as q on q.k = p.k where q.a = 1) as x where a = 1"},
		{"should say to write the table of a body beside another", "with x as (select k, a from p where a = 1) select x.k, c.v from x join c on c.p = x.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE",
			"select x.k, c.v from p as x join c on c.p = x.k where x.a = 1"},
		{"should say to write the table of a body in a left join in ON", "select p.k, x.v from p left join (select p, v from c where v = 'x') as x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON",
			"select p.k, x.v from p left join c as x on x.p = p.k and x.v = 'x'"},
		{"should say to join the table of a grouped body and group", "with x as (select p, count(*) as n from c group by p) select p.k, p.a, n from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, p.a, count(*) as n from p join c on c.p = p.k group by p.k, c.p, p.a"},
		{"should say to group by the key of the other table where the select does not name it", "with x as (select p, count(*) as n from c group by p) select p.a, n from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.a, count(*) as n from p join c on c.p = p.k group by p.k, c.p, p.a"},
		{"should say to compute coalesce only with a row", "select p.k, x.g from p left join (select k, coalesce(v, '-') as g from c) as x on x.k = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.k = p.k"},
		{"should say to compute a literal only with a row", "select p.k, x.g from p left join (select k, 1 as g from c) as x on x.k = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then 1 end as g from p left join c as x on x.k = p.k"},
		{"should say to compute iif only with a row, and move the conditions to ON", "select p.k, x.g from p left join (select k, iif(v = 'x', 'yes', 'no') as g from c where v = 'x') as x on x.k = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then iif(x.v = 'x', 'yes', 'no') end as g from p left join c as x on x.k = p.k and x.v = 'x'"},
		{"should say to compute case only with a row", "select p.k, x.g from p left join (select k, case when v is null then 'none' else 'some' end as g from c) as x on x.k = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then case when x.v is null then 'none' else 'some' end end as g from p left join c as x on x.k = p.k"},
		{"should say to compute a value of a body only with a row where WHERE names it", "with x as (select p, coalesce(v, '-') as g from c) select p.k, g from p left join x on x.p = p.k where g = '-' or g like 'x'", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.p = p.k where case when x.k is not null then coalesce(x.v, '-') end = '-' or case when x.k is not null then coalesce(x.v, '-') end like 'x'"},
		{"should say to test a key for NULL in place of a value that is not NULL", "with x as (select p, 1 as g from c) select p.k from p left join x on x.p = p.k where g is null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table, and test k for NULL in its place",
			"select p.k from p left join c as x on x.p = p.k where x.k is null"},
		{"should say to test a key for NULL in place of a coalesce with a literal", "select p.k, g from p left join (select p, coalesce(v, '-') as g from c) as x on x.p = p.k where x.g is not null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table, and test k for NULL in its place",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.p = p.k where x.k is not null"},
		{"should say to compute a value of a body only with a row where ON names it", "with x as (select p, coalesce(v, '-') as g from c) select p.k, g from p left join x on x.p = p.k and g = '-'", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.p = p.k and coalesce(x.v, '-') = '-'"},
		{"should say to compute a value of a body only with a row under an aggregate and a group", "with x as (select p, 1 as g from c) select p.a, count(g), g from p left join x on x.p = p.k group by p.a, g", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.a, count(case when x.k is not null then 1 end), case when x.k is not null then 1 end as g from p left join c as x on x.p = p.k group by p.a, g"},
		{"should say to compute a value of a body inside a body only with a row", "with y as (select p, coalesce(v, '-') as g from c), x as (select p as q, g from y) select p.k, x.g from p left join x on x.q = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.p = p.k"},
		{"should say to compute a value only with a row for the table before RIGHT JOIN", "select p.k, x.g from (select p, 1 as g from c where v = 'x') as x right join p on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then 1 end as g from p left join c as x on x.p = p.k and x.v = 'x'"},
		{"should say to name the columns of a body in place of *", "select * from p left join (select p, v from c) as x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.*, x.p, x.v from p left join c as x on x.p = p.k"},
		{"should say to name the columns of a body in place of * for an inner join", "select x.* from p join (select v, k + 1 as n from c where v = 'x') as x on p.k = 1", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select x.v, x.k + 1 as n from c as x join p on p.k = 1 where x.v = 'x'"},
		{"should keep * for a body that shows every column", "with x as (select * from c where v = 'x') select * from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE",
			"select * from p join c as x on x.p = p.k where x.v = 'x'"},
		{"should say to put a condition on an aggregate in HAVING", "with x as (select p, count(*) as n from c group by p) select p.k, x.n from p join x on x.p = p.k and x.n > 1", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names, with the conditions on an aggregate in HAVING; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as n from p join c on c.p = p.k group by p.k, c.p having count(*) > 1"},
		{"should say to put a condition on an aggregate in WHERE in HAVING", "with x as (select p, count(*) as n from c group by p) select p.k, x.n from x left join p on x.p = p.k where n > 1", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names, with the conditions on an aggregate in HAVING; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as n from c left join p on c.p = p.k group by p.k, c.p having count(*) > 1"},
		{"should say to write a value under the name of a column in an inner join", "with x as (select k, p, coalesce(v, '-') as v from c) select x.k, x.v from p join x on x.p = p.k where x.v = '-'", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select x.k, coalesce(x.v, '-') as v from p join c as x on x.p = p.k where coalesce(x.v, '-') = '-'"},
		{"should say to write a column under the name of another", "select p.k, x.v from p left join (select p, k as v from c) as x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, x.k as v from p left join c as x on x.p = p.k"},
		{"should say to group by what the list has for a name", "with x as (select p, coalesce(v, '-') as v from c) select v, count(*) from p join x on x.p = p.k group by v", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select coalesce(x.v, '-') as v, count(*) from p join c as x on x.p = p.k group by coalesce(x.v, '-')"},
		{"should say to write an aggregate under the name of a column", "with x as (select p, max(k) as k from c group by p) select p.k, x.k from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, max(x.k) as k from p join c as x on x.p = p.k group by p.k, x.p"},
		{"should keep a * of the other table", "select p.*, x.v from p join (select p, v from c) as x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE",
			"select p.*, x.v from p join c as x on x.p = p.k"},
		{"should join on a literal of a body", "with x as (select k, 1 as q from c) select x.k, p.k from x join p on p.k = x.q", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select x.k, p.k from c as x join p on p.k = 1"},
		{"should say nothing of a subquery that nothing names", "select p.k from p left join (select p, exists (select 1 from c) as g from c) as x on x.p = p.k where x.p is null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON",
			"select p.k from p left join c as x on x.p = p.k where x.p is null"},
		{"should test the column that is the first of its name", "select p.k from p left join (select p, v, coalesce(v, '-') as v from c) as x on x.p = p.k where x.v is null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON",
			"select p.k from p left join c as x on x.p = p.k where x.v is null"},
		{"should test the column of a * before a value of its name", "select p.k from p left join (select *, coalesce(v, '-') as v from c) as x on x.p = p.k where x.v is null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON",
			"select p.k from p left join c as x on x.p = p.k where x.v is null"},
		{"should say to keep the WHERE and HAVING of a grouped body", "with x as (select p, count(*) as n from c where v is not null group by p having count(*) > 1) select p.k, x.n from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as n from p join c as x on x.p = p.k where x.v is not null group by p.k, x.p having count(*) > 1"},
		{"should say to join the keys of groups by IN", "with x as (select p, max(k) as k from c group by p) select c.k, c.v from c join x on c.k = x.k", "CTE or subquery in FROM beside another table; where no two of its rows have the same value there, leave it out of FROM and write k IN (SELECT that value ...) with its FROM and the clauses after it, and k, with AS and its name in the SELECT, for that value elsewhere; and otherwise run its SELECT and the rest as two statements, and put their rows together in the application",
			"select k, v from c where k in (select max(k) from c group by p)"},
		{"should say to join the keys of groups by IN under a LIMIT", "with x as (select p, max(k) as m from c group by p) select c.v from x join c on c.k = x.m order by c.k desc limit 2", "CTE or subquery in FROM beside another table; where no two of its rows have the same value there, leave it out of FROM and write k IN (SELECT that value ...) with its FROM and the clauses after it, and k, with AS and its name in the SELECT, for that value elsewhere; and otherwise run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too",
			"select v from c where k in (select max(k) from c group by p) order by k desc limit 2"},
		{"should say to group by the value of an alias", "with x as (select p, coalesce(v, '-') as g from c) select x.g as v, count(*) from p join x on x.p = p.k group by v", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select coalesce(x.v, '-') as v, count(*) from p join c as x on x.p = p.k group by coalesce(x.v, '-')"},
		{"should say to group by the column of an alias", "with x as (select p, k from c) select x.p as v, count(*) from p join x on x.p = p.k group by v", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select x.p as v, count(*) from p join c as x on x.p = p.k group by x.p"},
		{"should see a join in parentheses", "select p.k, x.k from p join (select k, p, coalesce(v, '-') as g from c) as x on (x.p = p.k) and p.s = x.g", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, x.k from p join c as x on (x.p = p.k) and p.s = coalesce(x.v, '-')"},
		{"should say to write the value of an alias in the WHERE of the body", "with x as (select p, lower(v) as s from c where s = '-') select p.k from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k from p join c as x on x.p = p.k where lower(x.v) = '-'"},
		{"should say to write the value of an alias in the WHERE of the body after LEFT JOIN", "select p.k from p left join (select p, coalesce(v, '-') as s from c where s = '-') as x on x.p = p.k", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k from p left join c as x on x.p = p.k and coalesce(x.v, '-') = '-'"},
		{"should say to write the value of an alias in the WHERE around the body", "select p.k, coalesce(p.a, 0) as v from p join (select p from c) as x on x.p = p.k where v > 1", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, coalesce(p.a, 0) as v from p join c as x on x.p = p.k where coalesce(p.a, 0) > 1"},
		{"should say to use the key for a value that joins by IN", "with x as (select p, max(k) as latest from c group by p) select x.latest, c.v from c join x on c.k = x.latest", "CTE or subquery in FROM beside another table; where no two of its rows have the same value there, leave it out of FROM and write k IN (SELECT that value ...) with its FROM and the clauses after it, and k, with AS and its name in the SELECT, for that value elsewhere; and otherwise run its SELECT and the rest as two statements, and put their rows together in the application",
			"select k as latest, v from c where k in (select max(k) from c group by p)"},
		{"should take a value in the ON of its own body without CASE", "select p.k, x.k from p left join (select k, p, coalesce(v, '-') as g from c) as x on x.p = p.k and x.g = '-'", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, x.k from p left join c as x on x.p = p.k and coalesce(x.v, '-') = '-'"},
		{"should say to group by the columns of the other table that HAVING names", "with x as (select p, count(*) as n from c group by p) select p.k, x.n from p join x on x.p = p.k where x.n > p.a", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names, with the conditions on an aggregate in HAVING; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as n from p join c as x on x.p = p.k group by p.k, x.p, p.a having count(*) > p.a"},
		{"should keep a group by a computed column that is an alias too", "with x as (select p, coalesce(v, '-') as g from c) select lower(x.g) as g, count(*) from p join x on x.p = p.k group by g", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select lower(coalesce(x.v, '-')) as g, count(*) from p join c as x on x.p = p.k group by coalesce(x.v, '-')"},
		{"should keep a condition on a column of the other table that is an alias too", "select p.k, lower(p.s) as s from p join (select p from c) as x on x.p = p.k where s = 'x'", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in WHERE; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, lower(p.s) as s from p join c as x on x.p = p.k where p.s = 'x'"},
		{"should see an aggregate behind an alias", "with x as (select p, count(*) as n from c group by p) select p.k, x.n as total from p join x on x.p = p.k where total > 1", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names, with the conditions on an aggregate in HAVING; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as total from p join c as x on x.p = p.k group by p.k, x.p having count(*) > 1"},
		{"should see a test for NULL behind an alias", "select p.k, x.has as done from p left join (select p, 1 as has from c where v = 'x') as x on x.p = p.k where done is null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table, and test k for NULL in its place",
			"select p.k, case when x.k is not null then 1 end as done from p left join c as x on x.p = p.k and x.v = 'x' where x.k is null"},
		{"should say to test the key in the ON of the body", "select p.k, x.k from p left join (select k, p, coalesce(v, '-') as g from c) as x on x.p = p.k and x.g is not null", "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and test a column of the primary key of that table for NULL in place of a value that it computes",
			"select p.k, x.k from p left join c as x on x.p = p.k and x.k is not null"},
		{"should see an aggregate that is named by its text", `with x as (select p, count(*) from c group by p) select p.k, x."count(*)" as n from p join x on x.p = p.k`, "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as n from p join c as x on x.p = p.k group by p.k, x.p"},
		{"should see a value that is named by its text after LEFT JOIN", `select p.k, x."coalesce(v, '-')" as g from p left join (select p, coalesce(v, '-') from c) as x on x.p = p.k`, "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.p = p.k"},
		{"should join and group a value of the columns that the body groups by", "select p.k, x.g, x.n from p join (select p, coalesce(p, 0) as g, count(*) as n from c group by 1) as x on x.p = p.k", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, coalesce(x.p, 0) as g, count(*) as n from p join c as x on x.p = p.k group by p.k, x.p"},
		{"should see a value that is named by its text without the table", `select p.k, "coalesce(v, '-')" as g from p left join (select p as o, coalesce(v, '-') from c) as x on x.o = p.k`, "CTE or subquery in FROM beside another table; write its table in its place, with its conditions in ON; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT, and a value that it computes as CASE WHEN k IS NOT NULL THEN the value END, with a column k of the primary key of that table",
			"select p.k, case when x.k is not null then coalesce(x.v, '-') end as g from p left join c as x on x.p = p.k"},
		{"should say to group by an expression of the groups that the body does not show", "select p.k, x.n from p join (select p, count(*) as n from c group by p, coalesce(v, '-')) as x on x.p = p.k where x.n > 1", "CTE or subquery in FROM beside another table; join its table to the other, with its WHERE and HAVING, and GROUP BY the primary key of the other, each expression that it groups by, and the columns of the other that any clause names, with the conditions on an aggregate in HAVING; write what its list has for each of its columns, also those that * shows, in every clause, with AS and its name in the SELECT, and the value of an alias where anything but a lone term of ORDER BY names one that is no column of the FROM of its SELECT",
			"select p.k, count(*) as n from p join c as x on x.p = p.k group by p.k, x.p, coalesce(x.v, '-') having count(*) > 1"},
		{"should say to leave out an ORDER BY under an aggregate", "select sum(a) from (select a from p order by k)", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, and add its columns to the list of the body, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY",
			"select sum(a) from (select a from p)"},
		{"should say to leave out an ORDER BY under a DISTINCT", "select distinct a from (select a from p order by k)", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, and add its columns to the list of the body, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY",
			"select distinct a from (select a from p)"},
		{"should say to move the ORDER BY of a DISTINCT by its own columns", "select a from (select distinct a from p order by a desc)", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY, and for an ORDER BY k outside the list of the DISTINCT, write GROUP BY in place of the DISTINCT, with min(k) in the list",
			"select a from (select distinct a from p) order by a desc"},
		{"should say to group for the ORDER BY of a DISTINCT by another column", "select a from (select distinct a from p order by k)", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY, and for an ORDER BY k outside the list of the DISTINCT, write GROUP BY in place of the DISTINCT, with min(k) in the list",
			"select a from (select a, min(k) as first from p group by a) order by first"},
		{"should say to show the column of an ORDER BY", "select k from (select k from p order by a, k) as x", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, and add its columns to the list of the body, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY",
			"select k from (select k, a from p) as x order by a, k"},
		{"should name a grouping term of a join by its table", "select n from (select count(*) as n from p join c on c.p = p.k group by p.k) as x order by n limit 2", ties + "add p.k to its list, and order by it too",
			"select n from (select count(*) as n, p.k as g from p join c on c.p = p.k group by p.k) as x order by n, g limit 2"},
		{"should say to show a key through each body", "select a from (select a from (select a from p) as y) as x order by a limit 2", ties + "add k to its list and to that of each body inside it that lacks it, under a name of its own, and order by it too",
			"select a from (select a, k from (select a, k from p) as y) as x order by a, k limit 2"},
		{"should say to show a key under another name than that of a result column", "select a as k from (select a from p) as x order by a limit 2", ties + "add k to its list, under a name of its own, and order by it too",
			"select a as k from (select a, k as key from p) as x order by a, key limit 2"},
		{"should say to show a key of a join under another name than that of a result column", "select v as k from (select c.v from p join c on c.p = p.k) order by v limit 2", ties + "add p.k, c.k to its list, under a name of its own, and order by it too",
			"select v as k from (select c.v, p.k as first, c.k as second from p join c on c.p = p.k) order by v, first, second limit 2"},
		{"should say to show a key under another name than that of a column of the body", "select k from (select a as k from p) as x order by k limit 2", ties + "add k to its list, under a name of its own, and order by it too",
			"select k from (select a as k, k as first from p) as x order by k, first limit 2"},
		{"should say to show a key only where a body lacks it", "select n from (select n from (select count(*) as n, a as v from p group by a, k) as y) as x order by n limit 2", ties + "add k, v to its list and to that of each body inside it that lacks it, under a name of its own, and order by it too",
			"select n from (select n, k, v from (select count(*) as n, a as v, k from p group by a, k) as y) as x order by n, k, v limit 2"},
		{"should name a grouping term as GROUP BY does", "select n from (select count(*) as n from p join c on c.p = p.k group by a) as x order by n limit 2", ties + "add a to its list, and order by it too",
			"select n from (select count(*) as n, a from p join c on c.p = p.k group by a) as x order by n, a limit 2"},
		{"should say to show a key in quotes under another name than that of a result column", "select a as \"order\" from (select a from (select k as \"order\", a from p) as y) order by a limit 1", ties + "add \"order\" to its list, under a name of its own, and order by it too",
			"select a as \"order\" from (select a, \"order\" as first from (select k as \"order\", a from p) as y) order by a, first limit 1"},
		{"should say to leave out the ORDER BY of a DISTINCT under an aggregate", "select count(*) from (select distinct a from p order by a)", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY, and for an ORDER BY k outside the list of the DISTINCT, write GROUP BY in place of the DISTINCT, with min(k) in the list",
			"select count(*) from (select distinct a from p)"},
		{"should name a key by its table where an alias after a * has its name", "select *, k as k from (select k, a from p) as x order by a limit 2", ties + "order by x.k too",
			"select *, k as k from (select k, a from p) as x order by a, x.k limit 2"},
		{"should say to name a subquery whose key a result column of a DISTINCT hides", "select distinct k, a as k from (select k, a from p) order by a limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add x.k to the ORDER BY, with x as the alias of the subquery",
			"select distinct k, a as k from (select k, a from p) as x order by a, x.k limit 2"},
		{"should name also the rest of a key that a body shows in part two bodies down", "select n from (select n, a from (select count(*) as n, a from p group by a, s) as y) as x order by n limit 2", ties + "add s to its list and to that of each body inside it that lacks it, under a name of its own, and order by it and a too",
			"select n from (select n, a, s from (select count(*) as n, a, s from p group by a, s) as y) as x order by n, s, a limit 2"},
		{"should name also the rest of a key that the body shows in part", "select n from (select a, count(*) as n from p group by a, s) as x order by n limit 2", ties + "add s to its list, and order by it and a too",
			"select n from (select a, count(*) as n, s from p group by a, s) as x order by n, s, a limit 2"},
		{"should name a key that a result column hides by its table", "select a as k from (select k, a from p) as x order by a limit 2", ties + "order by x.k too",
			"select a as k from (select k, a from p) as x order by a, x.k limit 2"},
		{"should say to name a subquery whose key a result column hides", "select a as k from (select k, a from p) order by a limit 2", ties + "order by x.k too, with x as the alias of the subquery",
			"select a as k from (select k, a from p) as x order by a, x.k limit 2"},
		{"should say to leave out a CTE that nothing reads", "with x as (select k from p order by k) select a from p", "part of a CTE that nothing reads; leave out the CTE",
			"select a from p"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := distinctDuo(t, 0)
			got := d.i.query(tc.refused)
			is.Equal(t, "not supported", got.err)
			message, _, _ := strings.Cut(got.message, " (at offset")
			is.Equal(t, "s4ql: not supported: "+tc.message, message)
			want := d.o.run(t, tc.refused)
			is.Equal(t, "", want.err, want.message)
			follow := d.run(tc.follow)
			follow.ok()
			rows := follow.got.rows
			if strings.LastIndex(tc.follow, "order by") <= strings.LastIndex(tc.follow, ")") {
				slices.Sort(rows)
				slices.Sort(want.rows)
			}
			is.EqualSlice(t, want.rows, rows)
		})
	}

	for _, tc := range []struct{ name, refused, message string }{
		{"should name no rewrite for EXISTS in a body after LEFT JOIN", "select p.k, x.g from p left join (select p, exists (select 1 from c where v = 'x') as g from c) as x on x.p = p.k", "CTE or subquery in FROM beside another table; no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name no rewrite for a subquery in a body after LEFT JOIN", "select p.k, x.g from p left join (select p, (select max(k) from c) as g from c) as x on x.p = p.k", "CTE or subquery in FROM beside another table; no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name no rewrite for a join on an aggregate", "with x as (select p, count(*) as n from c group by p) select x.p, p.k from x join p on p.k = x.n", "CTE or subquery in FROM beside another table; no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name no rewrite for a join on a value that a body computes", "with x as (select k, p + 1 as q from c) select x.k, p.k from x join p on p.k = x.q", "CTE or subquery in FROM beside another table; no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a test for NULL of a value that can be NULL in the body", "select p.k from p left join (select p, coalesce(v, p) as g from c) as x on x.p = p.k where g is null", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a computed value that is a condition", "select p.k from p join (select p, k + 1 as g from c) as x on x.p = p.k where g", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name the application for a total over a body with LIMIT", "with x as (select k, p from c order by k limit 3) select count(*) from p join x on x.p = p.k", "CTE or subquery in FROM beside another table; run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too"},
		{"should name the application for a total over a body with DISTINCT", "with x as (select distinct p, v from c) select sum(p.a) from x join p on p.k = x.p", "CTE or subquery in FROM beside another table; run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too"},
		{"should name the application for a LIMIT over a body with LIMIT", "with x as (select k, p from c order by k limit 3) select p.k, x.k from p join x on x.p = p.k order by p.k, x.k limit 1", "CTE or subquery in FROM beside another table; run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too"},
		{"should name two statements for a range join of a body with LIMIT", "with x as (select k from c order by k limit 2) select p.k from x join p on p.k > x.k", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a third table that is joined on a value", "select p.k, y.k from p join (select p, k + 1 as g from c) as x on x.p = p.k join p as y on y.k = x.g", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a LIKE after LEFT JOIN", "select p.k, x.g from p left join (select p, coalesce(v, '-') like 'x%' as g from c) as x on x.p = p.k", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name the application for a LIMIT in the order of a literal of the body", "select p.a, x.k from p join (select k, p, 1 as g from c) as x on x.p = p.k order by x.g, x.k desc, p.k limit 1", "CTE or subquery in FROM beside another table; run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too"},
		{"should name two statements for the order of a literal of the body", "select p.a, x.k from p join (select k, p, 1 as g from c) as x on x.p = p.k order by x.g, x.k desc, p.k", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a grouped body beside another", "with x as (select p, count(*) as n from c group by p), y as (select a, count(*) as m from p group by a) select x.p, x.n, y.m from x join y on y.a = x.p", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a grouped body beside itself", "with x as (select p, count(*) as n from c group by p) select x.p, y.n from x join x as y on y.p = x.p", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a grouped body beside one with LIMIT", "select x.p, x.n, y.k from (select p, count(*) as n from c group by p) as x join (select k, a from p order by k limit 2) as y on y.a = x.p", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a test for NULL of a value after a *", "select p.k from p left join (select *, coalesce(k, 1) as v from c) as x on x.p = p.k where x.v is null", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a value that joins a body found by its key", "select p.k, x.k from p join (select k, coalesce(v, '-') as g from c where k = 1) as x on p.s = x.g", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for one row before LEFT JOIN", "with x as (select max(k) as m from c) select x.m, p.s from x left join p on p.k = x.m", "CTE or subquery in FROM beside another table; run its SELECT in a statement of its own, and give what it reads as arguments, as in k IN (?, ?), then put the rows of the two together in the application"},
		{"should name two statements for a test for NULL of a literal after a *", "select p.k from p left join (select *, 1 as v from c) as x on x.p = p.k where x.v is null", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a value that joins a body grouped by a position", "with x as (select p, max(k) as m from c group by 1) select c.v from c join x on c.k = x.m", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a value that joins a body with a bare name", "select p.k, v from p join (select *, k - 1 as o from c) as x on p.k = x.o", "CTE or subquery in FROM beside another table; no general rewrite as one SELECT gives these rows; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a column outside the groups", "select p.k, x.latest from p join (select p, v, max(k) as latest from c group by p) as x on x.p = p.k where x.v = 'x'", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a value that joins a body with an alias in WHERE", "with x as (select p, coalesce(p, 0) as o, max(k) as m from c where o > 1 group by p) select p.k from p join x on p.k = x.m", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for another value of what a term of the groups reads", "select p.k, x.m from p join (select p, coalesce(v, '') as g, max(k) as m from c group by p, lower(v)) as x on x.p = p.k where x.g = 'x'", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a group by an alias that can be a column", "select p.k, x.m from p join (select p, v as s, max(k) as m from c group by p, s) as x on x.p = p.k where x.s = 'x'", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a group by an alias of a literal", "select x.f as t, count(*) from p join (select p, 2 as f from c) as x on x.p = p.k group by t", "CTE or subquery in FROM beside another table; run its SELECT and one of the rows of the other tables as two statements, and join the rows in the application, with the aggregates, GROUP BY, DISTINCT, and LIMIT there too"},
		{"should name two statements for a group after LEFT JOIN", "select p.k, x.n from p left join (select p, count(*) as n from c group by p) as x on x.p = p.k", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for LIMIT after LEFT JOIN", "select p.k, x.k from p left join (select k, p from c order by k limit 2) as x on x.p = p.k", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
		{"should name two statements for a group whose aggregate is in the ON of a left join", "with x as (select p, count(*) as n from c group by p) select x.p, p.k from x left join p on p.k = x.p and x.n > 1", "CTE or subquery in FROM beside another table; run its SELECT and the rest as two statements, and put their rows together in the application"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := distinctDuo(t, 0)
			got := d.i.query(tc.refused)
			is.Equal(t, "not supported", got.err)
			message, _, _ := strings.Cut(got.message, " (at offset")
			is.Equal(t, "s4ql: not supported: "+tc.message, message)
			want := d.o.run(t, tc.refused)
			is.Equal(t, "", want.err, want.message)
		})
	}

	t.Run("should say to give the values of a body of one row as arguments, also under an aggregate", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, refused := range []string{
			"with x as (select max(p) as m from c) select count(*) from p join x on p.k < x.m",
			"with x as (select 6 as m) select count(*) from p cross join x on p.k < x.m",
		} {
			message, _, _ := strings.Cut(d.i.query(refused).message, " (at offset")
			is.Equal(t, "s4ql: not supported: CTE or subquery in FROM beside another table; run its SELECT in a statement of its own, and give the values of its one row as arguments", message)
			follow := d.run("select count(*) from p where k < ?", 6)
			follow.ok()
			is.EqualSlice(t, d.o.run(t, refused).rows, follow.got.rows)
		}
	})

	t.Run("should refuse a window function in a body beside another table by its own name", func(t *testing.T) {
		d := distinctDuo(t, 0)
		got := d.i.query("select p.k, x.k from p join (select k, p, row_number() over (partition by p order by k desc) as n from c) as x on x.p = p.k where x.n = 1")
		is.Equal(t, "not supported", got.err)
		is.True(t, !strings.Contains(got.message, "beside another table"), got.message)
	})

	t.Run("should say in two steps to compute a condition only with a row", func(t *testing.T) {
		d := distinctDuo(t, 0)
		const refused = "select p.k, x.g from p left join (select p, v is null as g from c) as x on x.p = p.k"
		is.True(t, strings.Contains(d.i.query(refused).message, "as CASE WHEN k IS NOT NULL THEN the value END"))
		second := d.i.query("select p.k, case when x.k is not null then x.v is null end as g from p left join c as x on x.p = p.k")
		is.True(t, strings.Contains(second.message, "write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END"), second.message)
		follow := d.run("select p.k, case when x.k is not null then case when x.v is null then 1 when x.v is not null then 0 end end as g from p left join c as x on x.p = p.k")
		follow.ok()
		want, rows := d.o.run(t, refused).rows, follow.got.rows
		slices.Sort(want)
		slices.Sort(rows)
		is.EqualSlice(t, want, rows)
	})

	t.Run("should say to give the rows of a limited body beside a table as arguments", func(t *testing.T) {
		d := distinctDuo(t, 0)
		const refused = "with x as (select k from p order by k desc limit 2) select c.k from x join c on c.p = x.k"
		got := d.i.query(refused)
		is.True(t, strings.Contains(got.message, argument), got.message)
		keys := d.i.query("select k from p order by k desc limit 2").rows
		is.Equal(t, 2, len(keys))
		follow := d.run("select k from c where p in (?, ?)", 7, 6)
		is.EqualSlice(t, []string{"7", "6"}, keys)
		follow.ok()
		is.EqualSlice(t, d.o.run(t, refused).rows, follow.got.rows)
	})

	t.Run("should say to read a tree level by level", func(t *testing.T) {
		d := newDuo(t, 0, "create table n (k int primary key, parent int) strict, without rowid", "create index np on n (parent)",
			"insert into n values (1, null)", "insert into n values (2, 1)", "insert into n values (3, 1)", "insert into n values (4, 3)", "insert into n values (5, 4)", "insert into n values (6, null)")
		const refused = "with recursive x as (select k from n where k = 1 union all select n.k from n join x on n.parent = x.k) select k from x"
		got := d.i.query(refused)
		is.True(t, strings.Contains(got.message, "read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next"), got.message)
		level := d.i.query("select k from n where k = 1").rows
		var tree []string
		for len(level) > 0 {
			tree = append(tree, level...)
			// Two arguments at a time, so that one text serves every level.
			var next []string
			for keys := range slices.Chunk(level, 2) {
				got := d.i.query(fmt.Sprintf("select k from n where parent in (%s, %s)", keys[0], keys[len(keys)-1]))
				is.Equal(t, "", got.err)
				next = append(next, got.rows...)
			}
			level = next
		}
		want := d.o.run(t, refused).rows
		slices.Sort(tree)
		slices.Sort(want)
		is.EqualSlice(t, want, tree)
	})

	t.Run("should say to run a compound SELECT as statements of their own", func(t *testing.T) {
		d := distinctDuo(t, 0)
		const refused = "select k from (select k from p where a = 1 union all select k from c) as x"
		got := d.i.query(refused)
		is.True(t, strings.Contains(got.message, "run each SELECT in a statement of its own, and put the rows together in the application"), got.message)
		rows := slices.Concat(d.i.query("select k from p where a = 1").rows, d.i.query("select k from c").rows)
		want := d.o.run(t, refused).rows
		slices.Sort(rows)
		slices.Sort(want)
		is.EqualSlice(t, want, rows)
	})

	t.Run("should say to run a subquery with a body as a statement of its own", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, tc := range []struct{ refused, alone string }{
			{"with x as (select k from p where a = 1) select k from c where p = (select max(k) from x)", "with x as (select k from p where a = 1) select max(k) from x"},
			{"select k from c where p = (select max(k) from (select k from p where a = 1))", "select max(k) from (select k from p where a = 1)"},
		} {
			got := d.i.query(tc.refused)
			is.True(t, strings.Contains(got.message, "in a statement of its own"), got.message)
			value := d.i.query(tc.alone).rows
			is.EqualSlice(t, []string{"6"}, value)
			follow := d.run("select k from c where p = ?", 6)
			follow.ok()
			is.EqualSlice(t, d.o.run(t, tc.refused).rows, follow.got.rows)
		}
	})

	t.Run("should say to call randomblob in the select", func(t *testing.T) {
		d := distinctDuo(t, 0)
		got := d.i.query("select length(r) from (select hex(randomblob(4)) as r from p) as x")
		is.Equal(t, "not supported", got.err)
		got = d.i.query("select r from (select k, hex(randomblob(4)) as r from p) as x")
		is.True(t, strings.Contains(got.message, "randomblob in a CTE or a subquery in FROM; call it in the SELECT that reads the rows"), got.message)
		got = d.i.query("select hex(randomblob(4)) as r from (select k from p) as x")
		is.Equal(t, "", got.err)
		is.Equal(t, 7, len(got.rows))
	})

	t.Run("should refuse a type that the body gives as it refuses that of a column", func(t *testing.T) {
		d := distinctDuo(t, 0)
		got := d.i.query("select k from (select k, count(*) as n from p group by k) as x where n = 'a'")
		is.Equal(t, "s4ql: not supported: a string literal compared with the column x.n of type INTEGER", got.message)
		got = d.i.query("select k from (select k, count(*) as n from p group by k) where n = 'a'")
		is.Equal(t, "s4ql: not supported: a string literal compared with the column n of type INTEGER", got.message)
	})
}

func TestEngine_bodyPlan(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"with x(b) as (select k from t where v = 1) select b from x where b > 2", `query
  project b
    filter b > 2
      scan x
merged body x (b)
  project k
    filter v = 1
      scan t
`},
		{"select n from (select count(*) as n from t) where n > 2", `query
  project n
    filter n > 2
      scan body
streamed body
  project count(*) as n
    aggregate count(*)
      scan t
`},
	} {
		s, err := stmt.Check(tc.src)
		is.NotError(t, err)
		is.Equal(t, tc.want, engine.Format(engine.NewPlan(s)), tc.src)
	}
}

func TestEngine_bodyStreams(t *testing.T) {
	// Each body here would be merged but for the one thing that its name says.
	for _, tc := range []struct {
		name, src string
		merged    bool
	}{
		{"should merge a plain body", "select k from (select k, a + 1 as w from t) where w = 1", true},
		{"should merge a join", "select k from (select t.k, u.v from t join u on u.k = t.k) where v = 1", true},
		{"should merge a join of three tables", "select k from (select t.k, w.v from t join u on u.k = t.k left join u as w on w.k = u.v) where v = 1", true},
		{"should stream a join of three tables with LIMIT", "select k from (select t.k, w.v from t join u on u.k = t.k left join u as w on w.k = u.v order by t.k, u.k, w.k limit 2) where v = 1", false},
		{"should merge a constant that is alone in the list", "select k, one from (select k, 1 as one from t) where k = 1", true},
		{"should stream a constant in a condition", "select k from (select k, 1 as one from t) where one = 1", false},
		{"should stream a constant in an expression", "select one + 1 from (select k, 1 as one from t)", false},
		{"should stream a constant in ORDER BY", "select k from (select k, 1 as one from t) order by one", false},
		{"should stream a constant under DISTINCT", "select distinct k from (select k, 1 as one from t)", false},
		{"should stream a constant under an aggregate", "select count(*) from (select k, 1 as one from t)", false},
		{"should merge a comparison that is alone in the list", "select w from (select k, a > 1 as w from t)", true},
		{"should stream a comparison that the select tests for NULL", "select w, w is null from (select k, a > 1 as w from t)", false},
		{"should stream a comparison in a condition", "select k from (select k, a > 1 as w from t) where w = 1", false},
		{"should merge a comparison that an aggregate takes", "select max(w) from (select k, a > 1 as w from t)", true},
		{"should stream LIMIT", "select k from (select k from t order by k limit 2) where k = 1", false},
		{"should stream DISTINCT", "select k from (select distinct k from t) where k = 1", false},
		{"should stream GROUP BY", "select k from (select k from t group by k) where k = 1", false},
		{"should stream an aggregate", "select n from (select count(*) as n from t)", false},
		{"should stream a body without FROM", "select n from (select 1 as n)", false},
		{"should merge an OR of the body and one of the select", "select k from (select k, a from t where a = 1 or a = 2) where k = 1 or a = 1", true},
		{"should stream a constant in an OR", "select k from (select k, 1 as one from t) where k = 1 or one = 1", false},
		{"should stream a comparison in an OR", "select k from (select k, a > 1 as w from t) where k = 1 or k = 2 and w = 1", false},
		{"should merge a CASE", "select k from (select k, case when a > 1 then 1 else 0 end as w from t) where w = 1", true},
		{"should stream a CASE without a column in a condition", "select k from (select k, coalesce(null, 1) as one from t) where one = 1", false},
		{"should stream a comparison in a CASE", "select coalesce(w, 0) from (select k, a > 1 as w from t)", false},
		{"should merge under count(distinct x)", "select count(distinct w) from (select k, a + 1 as w from t)", true},
		{"should stream under an aggregate of randomblob", "select count(randomblob(k)) from (select k from t)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := stmt.Check(tc.src)
			var refused *stmt.NotSupportedError
			is.True(t, !errors.As(err, &refused), tc.src)
			is.NotError(t, err)
			is.Equal(t, tc.merged, engine.NewPlan(s).(*engine.Query).Body.Merged)
		})
	}

	t.Run("should stream a body whose expressions would grow over 1,000 terms when merged", func(t *testing.T) {
		wide := "k" + strings.Repeat(" + k", 40)
		src := "select z from (select " + strings.ReplaceAll(wide, "k", "w") + " as z from (select " + wide + " as w from t))"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		q := engine.NewPlan(s).(*engine.Query)
		is.True(t, q.Body.Merged)
		is.True(t, !q.Body.Query.Body.Merged)
		d := newDuo(t, 0, "create table t (k int primary key) strict, without rowid", "insert into t values (3)")
		d.run(src).ok()
	})
}

// bodies reports whether s is a select over a common table expression or a subquery in FROM.
func bodies(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.Body != nil
}

// judgeBody compares the answer got of the engine to the call c of the select s over a body, and the event
// of the statement, or nil, with [stmttest.BodyModel] on the database of o, as [judgeJoin] does, and its
// rows with those that SQLite gives for the text.
func judgeBody(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	text := o.run(t, c.Src, args...)
	if strings.Contains(text.err, "no such ") {
		if got.err != text.err {
			return fail("the engine gives %v, and SQLite %v", got, text)
		}
		return ""
	}
	if failure := judgeAdvice(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	innermost := s
	for innermost.Body != nil {
		innermost = innermost.Body.Select
	}
	if forced != nil && forced.Index != "" && (!innermost.HasTable() || !slices.ContainsFunc(o.joinTable(t, innermost.Table).Indexes, func(ix stmttest.TableIndex) bool { return ix.Name == forced.Index })) {
		forced = nil
	}
	table := func(n stmt.Name) stmttest.JoinTable {
		if _, columns := o.columns(t, n.Value); columns == nil {
			return stmttest.JoinTable{}
		}
		return o.joinTable(t, n)
	}
	m, err := stmttest.PlanBody(s, args, table, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of bodies does not hold the statement: %v", err)
	}
	failure, err := m.Judge(joinOutcome(got, event), count)
	switch {
	case err != nil:
		return fail("the model of bodies fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && text.err == "1/1: integer overflow" && limitsSums(s):
		// SQLite sums groups that the LIMIT leaves out where it sorts them after it has formed them, also
		// over a table. The model has the rows.
	case got.err == "" && text.err == "1/1: integer overflow" && sumsOtherwise(t, o, c.Src, args, innermost, got):
		// The running total of a sum overflows in one order of the rows and not in another, and the engine
		// and SQLite may choose two. The model has the rows of the engine's order.
	case got.err == "" && c.Query && (text.err != "" || unsigned(text) != unsigned(got)):
		return fail("the engine gives %v, and SQLite for the text %v", got, text)
	}
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("advice followed: " + c.Follows)
	}
	return ""
}

// limitsSums reports whether the select s, or a body in it, has a LIMIT on groups with a sum.
func limitsSums(s *stmt.Select) bool {
	for ; s != nil; s = s.Body.Select {
		if s.GroupBy != nil && s.Limited() && slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool { return sums(r.Value.Expression) }) {
			return true
		}
		if s.Body == nil {
			return false
		}
	}
	return false
}

// sumsOtherwise reports whether SQLite gives the answer got for the text src when it reads the table of the
// innermost select by another path than the one that its planner chose: by the primary key or by an index,
// in either direction.
func sumsOtherwise(t testing.TB, o *oracle, src string, args []any, innermost *stmt.Select, got answer) bool {
	t.Helper()
	if !innermost.HasTable() {
		return false
	}
	// SQLite ignores NOT INDEXED for a table without rowids, whose primary key has an index of this name.
	paths := []string{fmt.Sprintf(" indexed by %q", "sqlite_autoindex_"+innermost.Table.Value+"_1")}
	for _, ix := range o.joinTable(t, innermost.Table).Indexes {
		paths = append(paths, fmt.Sprintf(" indexed by %q", ix.Name))
	}
	at := max(innermost.Table.Offset+len(innermost.Table.Raw), innermost.Alias.Offset+len(innermost.Alias.Raw))
	defer func() { is.Equal(t, "", o.run(t, "pragma reverse_unordered_selects = off").err) }()
	for _, reverse := range []string{"off", "on"} {
		is.Equal(t, "", o.run(t, "pragma reverse_unordered_selects = "+reverse).err)
		for _, path := range paths {
			if a := o.run(t, src[:at]+path+src[at:], args...); a.err == "" && unsigned(a) == unsigned(got) {
				return true
			}
		}
	}
	return false
}

// sums reports whether the expression e calls sum.
func sums(e stmt.Expression) bool {
	return e.Aggregate == stmt.AggSum || slices.ContainsFunc(e.Operands, sums)
}

// checkBodyModel runs the call c of the select s over a body on both instances of the pair and compares
// each with SQLite, as [judgeBody] says: the other instance reads every row of the table.
func (p *pair) checkBodyModel(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	return p.checkModel(c, "cte: ", "select over a body", func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		return judgeBody(p.t, p.o, c, s, got, event, forced, count)
	})
}

// checkBody runs the call c of the select s over a body, which no profile wrote for the model: its rows
// are compared with SQLite's as a multiset, and an error that s4ql has alone with what the text can fail by.
func (p *pair) checkBody(c stmttest.Call, s *stmt.Select) string {
	t := p.t
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	run := p.i.execValues
	if c.Query {
		run = p.i.queryValues
	}
	a := run(c.Src, values(c.Args))
	p.last = a
	p.y.add(c.Src, a)
	if kind, failure := checkArguments(c, a); kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	p.y.compared()
	want := p.o.run(t, c.Src, oracleArgs(c.Args)...)
	p.prev, _ = p.o.changes(t)
	evaluated := func(err string) bool { return err == tooBig || err == "1/1: integer overflow" }
	switch {
	case a.err == "not supported":
		p.y.excused("a refusal of a select over a body outside its profile")
	case a.err == want.err && a.err != "":
	case a.err == evaluationError, evaluated(a.err) && (want.err == "" || evaluated(want.err)):
		return p.unmodelled(c, a, false)
	case a.err != "" || want.err != "" && !evaluated(want.err):
		return fail("the engine gives %v (%v), and SQLite %v", a, a.message, want)
	case want.err != "":
		p.y.excused("SQLite's error in a select over a body outside its profile")
	case c.Query && unsigned(a) != unsigned(want):
		return fail("the engine gives %v, and SQLite %v", a, want)
	default:
		p.count("cte: select over a body outside its profile")
	}
	return ""
}

func TestPair_checkBodyModel(t *testing.T) {
	t.Run("should take the rows of a sum whose running total overflows only in the order that SQLite chooses, and hold them to SQLite's in another order", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		p.bodies = true
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table w (k int primary key, g int, h int not null, s text) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "create index w_g on w (g desc, h)"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into w values (1, 2, -1, 'b'), (2, 2, 2, null), (3, 3, 0, 'a'), (4, 1, -1, 'a'), (5, null, 2, null), (6, 2, 9223372036854775807, null)"}))
		const src = "with x as (select sum(h) as n from (select * from w where (6 / g > 1 or g < 1 and k >= 2) and h <> 0)) select n from x"
		is.Equal(t, "1/1: integer overflow", p.o.run(t, src).err)
		c := stmttest.Call{Src: src, Query: true, Supported: true}
		is.Equal(t, "", p.step(c))
		s, err := stmt.Check(src)
		is.NotError(t, err)
		innermost := s.(*stmt.Select).Body.Select.Body.Select
		got := answer{columns: "n ", rows: []string{"9223372036854775807"}}
		is.True(t, sumsOtherwise(t, p.o, src, nil, innermost, got))
		got.rows = []string{"9223372036854775806"}
		is.True(t, !sumsOtherwise(t, p.o, src, nil, innermost, got), "other rows")
	})
}

func TestPair_step_rewrites(t *testing.T) {
	const refused = "select p.k, x.g from p left join (select p, 1 as g from c) as x on x.p = p.k"
	for _, tc := range []struct{ name, src, differs string }{
		{"should take a statement that gives the rows of the refused one", "select p.k, case when x.k is not null then 1 end as g from p left join c as x on x.p = p.k", ""},
		{"should fail for a statement that gives other rows than the refused one", "select p.k, 1 as g from p left join c as x on x.p = p.k", "for the statement of the advice"},
		{"should fail for a statement that SQLite refuses where it takes the refused one", "select p.k from p left join d on d.p = p.k", "for the statement of the advice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPair(t, newInstance(t, engine.Options{}), tally{})
			for _, src := range []string{"create table p (k int primary key) strict, without rowid", "create table c (k int primary key, p int) strict, without rowid", "create index cp on c (p)",
				"insert into p values (1)", "insert into p values (2)", "insert into c values (1, 1)"} {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			got := p.step(stmttest.Call{Src: tc.src, Query: true, Supported: true, Rewrites: refused})
			is.True(t, strings.Contains(got, tc.differs) && (got == "") == (tc.differs == ""), got)
		})
	}

	t.Run("should take two statements that SQLite refuses for different tables", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		is.Equal(t, "", p.step(stmttest.Call{Src: "select p.k from c as x join p on p.k = x.p", Query: true, Supported: true, Rewrites: refused}))
	})
}
