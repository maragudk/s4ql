package engine_test

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"regexp"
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
	bodies := []struct{ name, src string }{
		{"merged", "(select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p) as x"},
		{"streamed", "(select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p order by k limit 6) as x"},
		{"merged into a join", "(select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p) as x join (select k as j from p order by j limit 6) as y on y.j = x.k"},
		{"streamed into a join", "(select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p order by k limit 6) as x join (select k as j from p order by j limit 6) as y on y.j = x.k"},
		{"held for a join", "(select k as j from p) as y join (select k, coalesce(r, a) as n, coalesce(s, k) as m, coalesce(a, 0) as i from p order by k limit 6) as x on x.k = y.j"},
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
				{"select k from BODY where n = 1", "an integer literal compared with the column x.n of type integer or real"},
				{"select k from BODY where 1.5 < n", "a real literal compared with the column x.n of type integer or real"},
				{"select k from BODY where m = 'x'", "a string literal compared with the column x.m of type one of several"},
				{"select k from BODY where k = 1 or n = 1", "an integer literal compared with the column x.n of type integer or real"},
				{"select k from BODY where n = n", "the column x.n of type integer or real compared with the column x.n of type integer or real"},
				{"select k from BODY where i = n", "the column x.n of type integer or real compared with the column x.i of type INTEGER"},
				{"select k from BODY where n in (1, 2)", "an integer literal compared with the column x.n of type integer or real"},
				{"select k, n from BODY order by n, k", "values of several types in ORDER BY"},
				{"select k, m as z from BODY order by z, k", "values of several types in ORDER BY"},
				{"select distinct n from BODY", "values of several types in DISTINCT"},
				{"select n, count(*) from BODY group by n", "values of several types in GROUP BY"},
				{"select max(n) from BODY", "values of several types in max"},
				{"select k, row_number() over (order by n, k) from BODY", "values of several types in ORDER BY"},
				{"select k, row_number() over (partition by i, m order by k) from BODY", "values of several types in PARTITION BY"},
				{"select sum(m) from BODY", "values of several types in sum"},
				{"select m + 1 from BODY", "column of values of several types in arithmetic"},
				{"select case when m = 'x' then 1 end from BODY", "values of several types compared with text"},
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

	t.Run("should number every row of a body with a window function, also where SQLite moves a condition into it", func(t *testing.T) {
		d := setup(t)
		const src = "select k from (select k, a, row_number() over (partition by a order by s || s || s, k) as rn from t%v) as x where a = 1 and rn = 1"
		is.Equal(t, tooBig, d.i.query(fmt.Sprintf(src, "")).err)
		is.Equal(t, "", d.o.run(t, fmt.Sprintf(src, "")).err)
		d.run(fmt.Sprintf(src, " where a = 1")).ok()
		// SQLite computes a column that nothing names here, too.
		d.run("select k from (select k, s || s || s as w, row_number() over (order by k) as rn from t) as x where rn = 1").is(tooBig)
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

	t.Run("should say no direction where what reads the rows needs them forward", func(t *testing.T) {
		for _, tc := range []struct{ q, bodies string }{
			{"select count(*) from (select a, count(*) as n from t group by a) as x", "streamed"},
			{"select n, count(*) from (select distinct k, a as n from t) as x group by n order by n", "streamed"},
			{"select k from (select distinct k, a from t) as x order by k limit 2", "streamed"},
			{"select sum(k) from (select k from (select distinct k, a from t) where k > 1 union select k from u) as x", "streamed,streamed"},
			{"select sum(k) from (select k from t union all select k from u) as x", "merged"},
		} {
			for seed := range uint64(12) {
				i.e.SetSeed(seed)
				is.Equal(t, "", i.query(tc.q).err, tc.q)
				ev, _ := h.last(t)
				is.Equal(t, tc.bodies, ev["statement.bodies"], tc.q)
				is.Equal(t, "", ev["statement.direction"], tc.q)
				is.Equal(t, "", strings.Trim(ev["statement.bodies.direction"], ","), tc.q)
			}
		}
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

// TestEngine_bodyDirectionBugs has a statement for each of two planted bugs that show in the direction of a body alone,
// since the access that the condition of the body leads to reads one row at most, or none, which no draw orders.
func TestEngine_bodyDirectionBugs(t *testing.T) {
	setup := []string{
		"create table items (k int primary key, s text, g int, h int) strict, without rowid", "create index items_g on items (g)",
		"insert into items values (1, 'b', 2, 1)", "insert into items values (3, 'A', 2, 5)", "insert into items values (4, 'c', 3, 1)",
	}
	const drawn = "backward forward"
	for _, tc := range []struct{ bug, q, without, with string }{
		// The condition gives one row by its key. Without it the body reads every row.
		{"bodyConditionDropped", "with owners as (select g, h from items where k = 1), x as (select distinct h from owners) select h from x where h = null", "", drawn},
		// The name k of the list is on lower(s), which can be NULL. By name it is on the key, which never is.
		{"bodyListByName", "with x4(n2, n3, k) as (select items.k, g as n2, lower(s) as n3 from items) select n2 from (select distinct x4.n2 from x4 where x4.k is null) as q7", drawn, ""},
	} {
		t.Run("should draw a direction for a body with or without the bug "+tc.bug+", and not both", func(t *testing.T) {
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
			is.Equal(t, tc.without, directions())
			is.Equal(t, tc.with, directions(tc.bug))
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

// TestEngine_bodyRefusals has the refusals of the engine and of the statement pass.
func TestEngine_bodyRefusals(t *testing.T) {

	for _, tc := range []struct{ refused, message string }{
		{"select a from (select a from p) as x order by a limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a from (select a, k from p) as x order by a limit 3", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"with x(b, c) as (select a, k from p) select b from x order by b limit 3", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select v from (select v from p join c on c.p = p.k) as x order by v limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select n from (select count(*) as n from p group by a) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select n from (select count(*) as n, a from p group by a) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select n from (select count(*) as n from p group by a + 1) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a from (select distinct a, s from p) as x order by a limit 4", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"with u as (select a from p union all select a from p), x as (select a, row_number() over (order by a) as rn from u) select a, rn from x order by a limit 1", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"with u as (select a from p union all select a from p), x as (select row_number() over (order by a) as rn from u) select rn from x limit 1", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select k from (select k, a, a, a, a, a, a from p) as x where k = 1", "more than five columns of one name in a CTE or a subquery in FROM"},
		{"select k, a from (select k, a from p order by a desc, k) as x", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"with recursive x as (select k from p) select k from x", "WITH RECURSIVE"},
		{"with x as materialized (select k from p) select k from x", "MATERIALIZED"},
		{"with x(a, b) as (values (1, 'x')) select b, a from x", "VALUES in a CTE or a subquery in FROM"},
		{"select v from (select c.v from p left join c on c.p = p.k join p as q on q.k = p.k) as x order by v limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select v from (select c.v, q.a from p join c on c.p = p.k and q.a = 1 join p as q on q.k = p.k) as x where a = 1", "ON that names q, a table after its join"},
		{"select sum(a) from (select a from p order by k)", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select distinct a from (select a from p order by k)", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select a from (select distinct a from p order by a desc)", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select a from (select distinct a from p order by k)", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select k from (select k from p order by a, k) as x", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select n from (select count(*) as n from p join c on c.p = p.k group by p.k) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a from (select a from (select a from p) as y) as x order by a limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a as k from (select a from p) as x order by a limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select v as k from (select c.v from p join c on c.p = p.k) order by v limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select k from (select a as k from p) as x order by k limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select n from (select n from (select count(*) as n, a as v from p group by a, k) as y) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select n from (select count(*) as n from p join c on c.p = p.k group by a) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a as \"order\" from (select a from (select k as \"order\", a from p) as y) order by a limit 1", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select count(*) from (select distinct a from p order by a)", "ORDER BY without LIMIT in a CTE or a subquery in FROM"},
		{"select *, k as k from (select k, a from p) as x order by a limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select distinct k, a as k from (select k, a from p) order by a limit 2", "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"},
		{"select n from (select n, a from (select count(*) as n, a from p group by a, s) as y) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select n from (select a, count(*) as n from p group by a, s) as x order by n limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a as k from (select k, a from p) as x order by a limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"select a as k from (select k, a from p) order by a limit 2", "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"},
		{"with x as (select k from p order by k) select a from p", "part of a CTE that nothing reads"},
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

	t.Run("should say to call randomblob in the select", func(t *testing.T) {
		d := distinctDuo(t, 0)
		got := d.i.query("select length(r) from (select hex(randomblob(4)) as r from p) as x")
		is.Equal(t, "not supported", got.err)
		got = d.i.query("select r from (select k, hex(randomblob(4)) as r from p) as x")
		is.True(t, strings.Contains(got.message, "randomblob in a CTE or a subquery in FROM"), got.message)
		got = d.i.query("select hex(randomblob(4)) as r from (select k from p) as x")
		is.Equal(t, "", got.err)
		is.Equal(t, 7, len(got.rows))
	})

	t.Run("should refuse two aggregates of randomblob that SQLite computes once, and draw for each where SQLite does", func(t *testing.T) {
		d := distinctDuo(t, 0)
		d.i.random.count()
		is.NotError(t, d.o.c.AddCountingRandomblob())
		const what = "duplicate aggregate with randomblob, over a CTE or a subquery in FROM that gives one value two names"
		for _, tc := range []struct{ src, at string }{
			{"select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b from p)", "min(randomblob(b))"},
			{"with x(a, b) as (select k + 1, k + 1 from p where k > 1) select min(randomblob(a)) = min(randomblob(b)) from x", "min(randomblob(b))"},
			{"select min(randomblob(a)) = min(randomblob(b)) from (select a, c as b from (select k as a, k as c from p))", "min(randomblob(b))"},
			{"select max(randomblob(c)), min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b, k + 9 as c from p)", "min(randomblob(b))"},
			{"select g from (select k as a, k as b, a as g from p) group by g having min(randomblob(a)) = min(randomblob(b))", "min(randomblob(b))"},
			{"select min(randomblob(a)) = min(randomblob(b)) from (select p.k as a, p.k as b from p join c on c.p = p.k)", "min(randomblob(b))"},
			{"select min(randomblob(a)) = min(randomblob(b)) from (select 4 as a, 4 as b from p)", "min(randomblob(b))"},
			{"select min(randomblob(x.a)) = min(randomblob(x.b)) from (select k as a, k as b from p) as x join c on c.p = x.a", "min(randomblob(x.b))"},
			{"select min(randomblob(x.a)) = min(randomblob(x.b)) from c join (select k as a, k as b from p) as x on c.p = x.a", "min(randomblob(x.b))"},
		} {
			for _, row := range d.o.runAsWritten(t, tc.src).rows {
				is.True(t, !strings.HasSuffix(row, "0"), tc.src+": SQLite draws once: "+row)
			}
			d.refused(what, tc.at, tc.src)
		}
		for _, src := range []string{
			"select min(randomblob(a)) = max(randomblob(b)) from (select k as a, k as b from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select k + 1 as a, 1 + k as b from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select distinct k as a, k as b from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b from p order by k limit 5)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select max(k) as a, max(k) as b from p group by a)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b from p union all select k, k from c)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select k as a, k as b, count(*) over () as n from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select 4 as a, 4 as b)",
			// SQLite keeps a value of a body apart from the same expression in the text around it.
			"select min(randomblob(k + 1)) = min(randomblob(b)) from (select k, k + 1 as b from p)",
			"select min(randomblob(a + 1)) = min(randomblob(b)) from (select k as a, k + 1 as b from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select a + 1 as a, k + 0 + 1 as b from (select k, k + 0 as a from p))",
			"select min(randomblob(4)) = min(randomblob(a)) from (select 4 as a from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select cast(k as int) as a, cast(k as integer) as b from p)",
			"select min(randomblob(a)) = min(randomblob(b)) from (select 16 as a, 17 as b from p)",
			"with x as (select k, k+k+k+k+k+k+k+k as a from p), y as (select k, a+a+a+a+a+a+a+a as a from x), z as (select k, a+a+a+a+a+a+a+a as a from y) select min(randomblob(k)) = max(randomblob(k + 1)) from z",
			"with x as (select k, k+k+k+k+k+k+k+k as a from p), y as (select k, a+a+a+a+a+a+a+a as a from x), z as (select k, a+a+a+a+a+a+a+a as a from y) select min(randomblob(16)) = min(randomblob(17)) from z",
			"with x as (select k, k+k+k+k+k+k+k+k as a from p), y as (select k, a+a+a+a+a+a+a+a as a from x), z as (select k, a+a+a+a+a+a+a+a as a from y) select min(randomblob(k)) = min(randomblob(k + 1)) from z",
			"select min(randomblob(a + 16)) = min(randomblob(b + 16)) from (select 0 as a, -0 as b from p)",
			// The first aggregate has 1,000 parts, the most that are compared.
			"select min(randomblob(a)) = min(randomblob(b)) from (select abs(k)" + strings.Repeat(" + k", 498) + " as a, k + 1 as b from p)",
			"with x as (select k, k+k+k+k+k+k+k+k as a from p), y as (select k, a+a+a+a+a+a+a+a as a from x), z as (select k, a+a+a+a+a+a+a+a as a from y) select min(randomblob(k)) = min(randomblob(k + 1)) from z having sum(a) > 0",
		} {
			want := d.o.runAsWritten(t, src)
			is.EqualSlice(t, []string{"0"}, want.rows, src)
			got := d.i.query(src)
			is.Equal(t, "", got.err, src+" "+got.message)
			is.EqualSlice(t, want.rows, got.rows, src)
		}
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
		{"should stream a number", "select k from (select k, row_number() over (partition by a order by k) as n from t) where k = 1", false},
		{"should stream a count over a window that nothing around it names", "select k from (select k, count(*) over () as n from t)", false},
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
	if !c.Draws && stmttest.Compounds(s) {
		return judgeCompound(t, o, c, s, got, event, forced, count)
	}
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	text := textAnswer(t, o, c.Src, args, got)
	if strings.Contains(text.err, "no such ") {
		if got.err != text.err {
			return fail("the engine gives %v, and SQLite %v", got, text)
		}
		return ""
	}
	if failure := judgeForm(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	if c.Draws {
		return judgeDraws(c, s, got, text, count)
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
	failure, err := m.Judge(o.outcome(t, s, got, event), count)
	switch {
	case err != nil:
		return fail("the model of bodies fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && text.err == "1/1: integer overflow" && limitsSums(s) && o.sumsWhole(t, c.Src, args, got):
		// SQLite sums groups that the LIMIT leaves out where it sorts them after it has formed them, also
		// over a table.
	case got.err == "" && text.err == "1/1: integer overflow" && sumsOtherwise(t, o, c.Src, args, s, got):
		// The running total of a sum overflows in one order of the rows and not in another, and the engine
		// and SQLite may choose two. The model has the rows of the engine's order.
	case got.err == "" && c.Query && text.String() != got.String():
		if otherZero(t, o, c.Src, args, s, got, text) {
			if count != nil {
				count(otherZeroKind)
			}
			break
		}
		kind := ""
		if o.reals {
			kind = ordersOtherwise(t, o, c.Src, args, s, got, text)
		}
		if kind != "" {
			if count != nil {
				count(kind)
			}
			break
		}
		return fail("%v", againstText(got, text))
	}
	countNeeds("a select over a body", got, event, count)
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("follows a refusal: " + c.Follows)
	}
	if c.Carries && count != nil {
		failure := got.err
		if got.eval != nil {
			failure = got.eval.Kind.Error()
		}
		stmttest.CountAnswer(s, failure, count)
	}
	return ""
}

// pathAnswers gives SQLite's answers for the select s with the text src when it reads the tables by another path than
// the ones that its planner chose: each table, also that of a subquery, by its primary key or by one of its indexes,
// every pair of them, the loops of the joins in the order of the text or in its own, what no path orders in
// either direction, the rows of a DISTINCT in a body sorted, as s4ql gives them where it sorts, or not, and those of a
// UNION before a UNION ALL first, as [unionsApart] writes them. The orders of the engine's rows are among these. Each
// comes with its text, which gives that answer until the next one.
func pathAnswers(t testing.TB, o *oracle, src string, args []any, s *stmt.Select) iter.Seq2[string, answer] {
	t.Helper()
	apart := unionsApart(src, s)
	if apart == src {
		return textAnswers(t, o, src, args, s)
	}
	return func(yield func(string, answer) bool) {
		for _, src := range []string{src, apart} {
			s, ok := stmtOf(src).(*stmt.Select)
			is.True(t, ok, src)
			for text, a := range textAnswers(t, o, src, args, s) {
				if !yield(text, a) {
					return
				}
			}
		}
	}
}

// unionsApart writes the text src of the select s so that SQLite gives the rows of a UNION before those of a UNION ALL
// after it, in the order of the text, as s4ql does: the arms up to the last UNION become a body of their own. SQLite
// otherwise merges the rows of all arms, in the order of the result columns.
func unionsApart(src string, s *stmt.Select) string {
	inserts := map[int]string{}
	var walk func(s *stmt.Select)
	walk = func(s *stmt.Select) {
		for _, inner := range s.Subqueries {
			walk(&inner)
		}
		if s.Body == nil {
			return
		}
		first := s.Body.Select
		walk(first)
		for _, arm := range s.Body.Arms {
			walk(arm.Select)
		}
		if s.Compound && first.Compound && (len(s.OrderBy) == 0 || namesAlike(s.Body)) {
			// The arms up to the last UNION, before one of UNION ALL.
			inserts[first.Span.Start], inserts[first.Span.End] = "select * from (", ")"
		}
	}
	walk(s)
	for _, at := range slices.Backward(slices.Sorted(maps.Keys(inserts))) {
		src = src[:at] + inserts[at] + src[at:]
	}
	return src
}

// namesAlike reports whether no arm of the body b names a column otherwise than the first does, so that an ORDER BY means
// the same columns with fewer arms in sight.
func namesAlike(b *stmt.Body) bool {
	first := b.Select
	for first.Compound {
		if !namesAlike(first.Body) {
			return false
		}
		first = first.Body.Select
	}
	name := func(r stmt.ResultColumn) string {
		if r.Alias.Raw != "" {
			return r.Alias.Fold()
		}
		return r.Column.Fold()
	}
	return !slices.ContainsFunc(b.Arms, func(a stmt.Arm) bool {
		for i, r := range a.Select.Results {
			if n := name(r); n != "" && (i >= len(first.Results) || n != name(first.Results[i])) {
				return true
			}
		}
		return false
	})
}

// textAnswers gives those of [pathAnswers] for one text.
func textAnswers(t testing.TB, o *oracle, src string, args []any, s *stmt.Select) iter.Seq2[string, answer] {
	t.Helper()
	join := regexp.MustCompile(`(left )?join `)
	// at are the ends of the names of the tables with the paths to each, and those of the bodies with a DISTINCT, with
	// the order that SQLite keeps only with a LIMIT, the last first.
	type named struct {
		at    int
		paths []string
		// order is whether the paths are the orders of a body. One can end with the name of its table, which its
		// ORDER BY follows.
		order bool
	}
	var tables []named
	has := func(at int, order bool) bool {
		return slices.ContainsFunc(tables, func(n named) bool { return n.at == at && n.order == order })
	}
	all := 1
	// windowed adds the orders of the primary key and of each index to a body that SQLite gives in the order of its
	// window.
	windowed := func(body *stmt.Select) {
		if !windowOfTables(body) || has(body.Span.End, true) {
			return
		}
		// orders are those of the loops, one of the keys of each table after another.
		orders := []string{""}
		for i := range len(body.Joins) + 1 {
			from, alias := body.Table, body.Alias
			if i > 0 {
				from, alias = body.Joins[i-1].Table, body.Joins[i-1].Alias
			}
			table := o.joinTable(t, from)
			if table.Columns == nil {
				return
			}
			var longer []string
			for _, ix := range append([]stmttest.TableIndex{{}}, table.Indexes...) {
				key, ok := stmttest.AccessKey(table.Columns, table.Indexes, stmttest.Access{Index: ix.Name})
				is.True(t, ok)
				var terms []string
				for _, k := range key {
					terms = append(terms, cmp.Or(alias.Raw, from.Raw)+"."+stmttest.Quote(table.Columns[k.Position].Name)+map[bool]string{true: " desc"}[k.Descending])
				}
				for _, order := range orders {
					longer = append(longer, order+map[bool]string{true: ", "}[order != ""]+strings.Join(terms, ", "))
				}
			}
			orders = longer
		}
		n := named{at: body.Span.End, order: true, paths: []string{""}}
		for _, order := range orders {
			n.paths = append(n.paths, " order by "+order+" limit 1000000")
		}
		tables, all = append(tables, n), all*len(n.paths)
	}
	sorted := func(body *stmt.Select) {
		if !body.Distinct || body.Limited() {
			return
		}
		at := body.Span.End
		if has(at, true) {
			return
		}
		order := func(n int) string {
			positions := " order by 1"
			for i := 2; i <= n; i++ {
				positions += fmt.Sprint(", ", i)
			}
			return positions + " limit 1000000"
		}
		n := 0
		for o.prepare(t, src[:at]+order(n+1)+src[at:]) == nil {
			n++
		}
		if n > 0 {
			tables, all = append(tables, named{at: at, order: true, paths: []string{"", order(n)}}), all*2
		}
	}
	add := func(name, alias stmt.Name) {
		if name.Raw == "" {
			return
		}
		if _, columns := o.columns(t, name.Value); columns == nil {
			return
		}
		at := max(name.Offset+len(name.Raw), alias.Offset+len(alias.Raw))
		if has(at, false) {
			return
		}
		// SQLite ignores NOT INDEXED for a table without rowids, whose primary key has an index of this name.
		n := named{at: at, paths: []string{fmt.Sprintf(" indexed by %q", "sqlite_autoindex_"+name.Value+"_1")}}
		for _, ix := range o.joinTable(t, name).Indexes {
			n.paths = append(n.paths, fmt.Sprintf(" indexed by %q", ix.Name))
		}
		tables, all = append(tables, n), all*len(n.paths)
	}
	var read func(s *stmt.Select)
	read = func(s *stmt.Select) {
		for _, inner := range s.Subqueries {
			read(&inner)
		}
		for _, j := range s.Joins {
			if j.Body == nil {
				add(j.Table, j.Alias)
				continue
			}
			read(j.Body.Select)
			for _, arm := range j.Body.Arms {
				read(arm.Select)
			}
		}
		if s.Body == nil {
			add(s.Table, s.Alias)
			return
		}
		if !s.Compound && !s.Body.Select.Compound {
			sorted(s.Body.Select)
			windowed(s.Body.Select)
		}
		read(s.Body.Select)
		for _, arm := range s.Body.Arms {
			read(arm.Select)
		}
	}
	read(s)
	slices.SortFunc(tables, func(a, b named) int {
		if a.at == b.at {
			return map[bool]int{true: -1, false: 1}[a.order]
		}
		return b.at - a.at
	})
	return func(yield func(string, answer) bool) {
		defer func() { is.Equal(t, "", o.run(t, "pragma reverse_unordered_selects = off").err) }()
		for _, reverse := range []string{"off", "on"} {
			is.Equal(t, "", o.run(t, "pragma reverse_unordered_selects = "+reverse).err)
			for path := range min(all, 200) {
				varied := src
				for _, n := range tables {
					varied = varied[:n.at] + n.paths[path%len(n.paths)] + varied[n.at:]
					path /= len(n.paths)
				}
				crossed := join.ReplaceAllStringFunc(varied, func(text string) string {
					if strings.HasPrefix(text, "left ") {
						return text
					}
					return "cross " + text
				})
				if !yield(crossed, o.run(t, crossed, args...)) || crossed != varied && !yield(varied, o.run(t, varied, args...)) {
					return
				}
				if kept := keepLeft(crossed); kept != crossed {
					k := o.run(t, kept, args...)
					if k.err == "" {
						// A call has no declared type, which the columns of an answer name.
						k.columns = columnsOf(t, o, crossed)
					}
					if !yield(kept, k) {
						return
					}
				}
			}
		}
	}
}

// keepLeft writes the text src so that SQLite makes no inner join of its left joins, whose tables it would read in an
// order of its own: the conditions after a left join test the columns of its table inside a call, through which SQLite
// does not see that a NULL fails them, and a body with one gives those columns from a call, for the conditions around it.
func keepLeft(src string) string {
	// The text without its literals, which can hold what looks like a clause. They are back at the end, in their order.
	literal := regexp.MustCompile(`'([^']|'')*'`)
	literals := literal.FindAllString(src, -1)
	src = literal.ReplaceAllLiteralString(src, "''")
	left := regexp.MustCompile(`left join \w+ as (\w+)`)
	after := regexp.MustCompile(` (join|where) `)
	end := regexp.MustCompile(`^ (group by|order by|limit|union) `)
	for _, m := range slices.Backward(left.FindAllStringSubmatchIndex(src, -1)) {
		at := after.FindStringIndex(src[m[1]:])
		if at == nil {
			continue
		}
		start := m[1] + at[0]
		stop, depth := start, 0
		for ; stop < len(src) && depth >= 0 && (depth > 0 || !end.MatchString(src[stop:])); stop++ {
			switch src[stop] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		column := regexp.MustCompile(`\b` + src[m[2]:m[3]] + `\.\w+`)
		src = src[:start] + column.ReplaceAllString(src[start:stop], "coalesce($0, null)") + src[stop:]
	}
	for i := range left.FindAllStringIndex(src, -1) {
		m := left.FindAllStringSubmatchIndex(src, -1)[i]
		start, depth := m[0], 0
		for ; start > 0 && depth >= 0; start-- {
			switch src[start-1] {
			case ')':
				depth++
			case '(':
				depth--
			}
		}
		if depth == 0 {
			// The select is in no body, and its columns have no name but that of the column.
			continue
		}
		// The loop ends before the bracket.
		start += len("(")
		list, rest, _ := strings.Cut(src[start:], " from ")
		list, isSelect := strings.CutPrefix(list, "select ")
		if !isSelect {
			continue
		}
		column := regexp.MustCompile(`^(` + src[m[2]:m[3]] + `\.(\w+))( as \w+)?$`)
		items := strings.Split(list, ", ")
		for i, item := range items {
			if c := column.FindStringSubmatch(item); c != nil {
				name := c[3]
				if name == "" {
					name = " as " + c[2]
				}
				items[i] = "coalesce(" + c[1] + ", null)" + name
			}
		}
		src = src[:start] + "select " + strings.Join(items, ", ") + " from " + rest
	}
	return regexp.MustCompile("''").ReplaceAllStringFunc(src, func(string) string {
		text := literals[0]
		literals = literals[1:]
		return text
	})
}

// otherZeroKind counts what [otherZero] takes.
const otherZeroKind = "a zero of the sign that SQLite gives on another path"

// otherZero reports whether SQLite's answer text for the select s with the text src differs from the engine's answer
// got in the signs of zeros alone, and SQLite gives got to the bit on another path to the tables: of the rows that a
// DISTINCT, a GROUP BY, an arm of a UNION, a min, or a max takes for equal, the first shows, and a zero can be the
// other one in another order.
func otherZero(t testing.TB, o *oracle, src string, args []any, s *stmt.Select, got, text answer) bool {
	t.Helper()
	if signless(got) != signless(text) {
		return false
	}
	for _, a := range pathAnswers(t, o, src, args, s) {
		if a.String() == got.String() {
			return true
		}
	}
	return false
}

// againstText says how the engine's answer got differs from SQLite's answer text for the text of the statement.
func againstText(got, text answer) string {
	difference := fmt.Sprintf("the engine gives %v, and SQLite for the text %v", got, text)
	if got.err == "" && text.err == "" && signless(got) == signless(text) {
		difference += ", which has zeros of other signs"
	}
	return difference
}

// signless gives the text of the answer a with 0.0 for each -0.0, to tell a zero of the other sign from another value.
func signless(a answer) string {
	b := a
	b.rows = nil
	for _, row := range a.rows {
		b.rows = append(b.rows, strings.ReplaceAll(row+",", "real -0,", "real 0,"))
	}
	// The rows of a select are in the order of their texts, which the sign moves.
	slices.Sort(b.rows)
	return b.String()
}

func TestOtherZero(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{
		"create table t (k int primary key, g int not null, x real not null) strict, without rowid",
		"insert into t values (1, 1, -1.0), (2, 1, 1.0), (3, 2, 3.0), (4, 2, 2.0)",
		"create index t_x on t (x desc)",
	} {
		is.Equal(t, "", o.run(t, src).err, src)
	}
	zeros := strings.NewReplacer("real -0", "real 0", "real 0", "real -0")
	for _, test := range []struct {
		name, src string
		expected  bool
	}{
		{"should take the zero of a DISTINCT that the other end of an index gives", "select distinct x * 0.0 as z from t", true},
		{"should take the zero of a max that the other end of an index gives", "select max(x * 0.0) as z from t", true},
		{"should take the zero of a group that the other end of an index gives", "select x * 0.0 as z from t group by x * 0.0", true},
		{"should take the zero of the last arm of a UNION on another path", "select 0.0 as z union select x * 0.0 from t where g = 1", true},
		{"should take the zero of a correlated subquery on another path", "select k, (select max(b.x * 0.0) from t as b where b.g = a.g) as z from t as a where a.k = 1", true},
		{"should take the zero over a DISTINCT that is sorted by its list", "select distinct x * 0.0 as z from (select distinct k * -1 as n, x from t where g = 1)", true},
		{"should take the zero over a DISTINCT over a UNION ALL that is sorted by its list", "select distinct x from (select distinct 1 as n, x * 0.0 as x, k * -1 as k from (select k, x from t where k = 1 union all select k, x from t where k = 2)) as q", true},
		{"should take the zero over a DISTINCT by an index of the table that ends it", "select max(z) as z from (select distinct k, x, (k - 4) * 0.0 as z from t)", true},
		{"should take the zero over a body with a window function in the order of its table", "select distinct x * 0.0 as z from (select x, k, row_number() over (order by x desc) as n from t where g = 1 or k = 3)", true},
		{"should take the zero of a UNION before the rows of a UNION ALL after it, which SQLite merges with them", "select z, count(*) as n from (select -0.0 as z, 5 as b union select -0.0, 5 union all select x * 0.0, g from t where k = 3) as q group by z", true},
		{"should take that zero of a UNION ALL inside a body, and with a UNION between two UNION ALL", "select z from (select * from (select -0.0 as z, 5 as b union all select -0.0, 5 union select -0.0, 6 union all select x * 0.0, g from t where k = 3) as p) as q group by z", true},
		{"should refuse the zero of the rows of the UNION ALL where the merge gives them last", "select z, count(*) as n from (select -0.0 as z, 0 as b union select -0.0, 5 union all select x * 0.0, g from t where k = 3) as q group by z", false},
		{"should refuse a zero that no row has", "select distinct x * 0.0 as z from t where g = 2", false},
		{"should refuse the zero of the first of two arms", "select 0.0 as z union select -0.0", false},
		{"should refuse the zero of the first arm of a UNION where the last has one sign", "select x * 0.0 as z from t where g = 1 union select x * -0.0 from t where g = 2", false},
		{"should refuse the zero of a plain select", "select x * 0.0 as z from t where k = 1", false},
		{"should refuse another value than a zero", "select max(x) as z from t", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := o.run(t, test.src)
			is.Equal(t, "", text.err)
			got := text
			got.rows = nil
			for _, row := range text.rows {
				if other := zeros.Replace(row); other != row {
					row = other
				} else {
					row += "1"
				}
				got.rows = append(got.rows, row)
			}
			is.Equal(t, test.expected, otherZero(t, o, test.src, nil, stmtOf(test.src).(*stmt.Select), got, text), got.String())
		})
	}
}

func TestJudgeText_sum(t *testing.T) {
	d := newDuo(t, 0, "create table f (k int primary key, g int, x real) strict, without rowid", "insert into f values (1, 1, 1e16), (2, 1, 1.0), (3, 1, -1e16), (4, 1, 3.0), (5, 1, 0.001), (6, 2, 2.0)")
	const src = "select g, sum(x) as s from (select g, x, row_number() over (order by k desc) as n from f) group by g order by g"
	got, want := d.i.query(src), d.o.run(t, src)
	is.True(t, got.String() != want.String())
	is.Equal(t, 2, len(got.rows))
	c := stmttest.Call{Src: src, Query: true}
	is.Equal(t, "", judgeText(t, d.o, c, stmtOf(src), got))
	good := got.rows
	got.rows = []string{good[1], good[0]}
	is.True(t, judgeText(t, d.o, c, stmtOf(src), got) != "", "should find rows in another order than that of ORDER BY beside a sum of another path")

	for _, src := range []string{
		"select g * 1.0 as h, sum(x) as s from (select g, x, row_number() over (order by k desc) as n from f) group by 1 order by 1",
		"select g * 1.0 as h, sum(x) as s from (select a.g, a.x, row_number() over (order by a.k desc, b.k) as n from f as a join f as b on b.k = a.k) group by 1 order by 1",
	} {
		got := d.i.query(src)
		is.Equal(t, 2, len(got.rows))
		c := stmttest.Call{Src: src, Query: true}
		is.Equal(t, "", judgeText(t, d.o, c, stmtOf(src), got))
		good := got.rows
		got.rows = []string{good[1], good[0]}
		is.True(t, judgeText(t, d.o, c, stmtOf(src), got) != "", "should find rows in another order of a real beside a sum")
		got.rows = []string{strings.Replace(good[0], "real 1", "real 0.5", 1), good[1]}
		is.True(t, judgeText(t, d.o, c, stmtOf(src), got) != "", "should find another real beside a sum")
	}

	t.Run("should find rows in another order of a key before a sum", func(t *testing.T) {
		const src = "select g, sum(x) as s from (select g, x, row_number() over (order by k desc) as n from f) group by g order by g, s"
		got := d.i.query(src)
		is.Equal(t, 2, len(got.rows))
		c := stmttest.Call{Src: src, Query: true}
		is.Equal(t, "", judgeText(t, d.o, c, stmtOf(src), got))
		got.rows = []string{got.rows[1], got.rows[0]}
		is.True(t, judgeText(t, d.o, c, stmtOf(src), got) != "")
	})

	for _, src := range []string{
		"select g, s from (select g, sum(x) as s from (select g, x, row_number() over (order by k desc) as n from f) group by g) order by g",
		"select g, sum(x) as s, sum(g) as sg from (select g, x, row_number() over (order by k desc) as n from f) group by g order by 3 desc",
		"select g, max(x) as m from (select a.g, a.x, row_number() over (order by a.k desc, b.k) as n from f as a join f as b on b.k = a.k) group by g having sum(n) > 0 order by g",
	} {
		got := d.i.query(src)
		is.Equal(t, 2, len(got.rows), src)
		c := stmttest.Call{Src: src, Query: true}
		is.Equal(t, "", judgeText(t, d.o, c, stmtOf(src), got))
		good := got.rows
		got.rows = []string{good[1], good[0]}
		is.True(t, judgeText(t, d.o, c, stmtOf(src), got) != "", "should find rows in another order of an integer, wherever the sum is: "+src)
		if strings.Contains(src, "max(x)") {
			got.rows = []string{strings.Replace(good[0], "real 1", "real 7", 1), good[1]}
			is.True(t, judgeText(t, d.o, c, stmtOf(src), got) != "", "should find another real where the list has no sum")
		}
	}
}

// The order of the rows decides which group is the greater, so SQLite's order for its window gives other rows.
func TestJudgeText_sumOtherwise(t *testing.T) {
	d := newDuo(t, 0, "create table f (k int primary key, g int, x real) strict, without rowid",
		"insert into f values (1, 1, -1e100), (2, 1, 1e16), (3, 1, -1e16), (4, 1, 1.0), (5, 1, 1e100), (6, 2, 0.5)")
	const (
		numbered = "(select g, x, row_number() over (order by x, k) as n from f)"
		joined   = "(select a.g, b.x, row_number() over (order by b.x, a.k, b.k) as n from f as a join f as b on b.k = a.k)"
		left     = "(select a.g, b.x, row_number() over (order by b.x, a.k, b.k) as n from f as a left join f as b on b.k = a.k)"
		// No path of SQLite orders the rows of the window as s4ql does.
		nested = "(select g, x, row_number() over (order by x, k) as n from (select k, g, x from f order by k limit 9))"
	)
	for _, test := range []struct {
		name, src string
		// rows of the engine, and wrong ones that SQLite gives by no order.
		rows  []string
		wrong [][]string
	}{
		{"a LIMIT keeps another group", "select g, sum(x) as s from " + numbered + " group by g order by s desc, g limit 1", []string{"1,real 1"}, [][]string{{"1,real 0.75"}, {"2,real 0"}}},
		{"a LIMIT keeps another group of a join", "select g, sum(x) as s from " + joined + " group by g order by s desc, g limit 1", []string{"1,real 1"}, [][]string{{"1,real 0.75"}, {"2,real 0"}}},
		{"a LIMIT keeps another group of a left join", "select g, sum(x) as s from " + left + " group by g order by s desc, g limit 1", []string{"1,real 1"}, [][]string{{"1,real 0.75"}, {"2,real 0"}}},
		{"a key of an integer orders the groups by the sum", "select g, sum(x) as s from " + numbered + " group by g order by sum(x) < 0.75 desc, g", []string{"2,real 0.5", "1,real 1"}, [][]string{{"1,real 1", "2,real 0.5"}}},
		{"a key of an integer orders the groups of a join by the sum", "select g, sum(x) as s from " + joined + " group by g order by sum(x) < 0.75 desc, g", []string{"2,real 0.5", "1,real 1"}, [][]string{{"1,real 1", "2,real 0.5"}}},
		{"a real stands beside the sum of a body", "select g, z, s from (select g, max(x) as z, sum(x) as s from " + numbered + " group by g) order by g", []string{"1,real 1e+100,real 1", "2,real 0.5,real 0.5"}, [][]string{{"1,real 1e+99,real 1", "2,real 0.5,real 0.5"}}},
		{"the key of an ORDER BY adds to the sum of a body that no path orders", "select g, s + 0.0 as z from (select g, sum(x) as s from " + nested + " group by g) order by z", []string{"2,real 0.5", "1,real 1"}, [][]string{{"1,real 1"}, {"2,real 0.5", "3,real 1"}}},
		{"the key of an ORDER BY is another real than the sum of a body that no path orders", "select g, s from (select g, max(x) as z, sum(x) as s from " + nested + " group by g) order by z desc", []string{"1,real 1", "2,real 0.5"}, [][]string{{"2,real 0.5", "1,real 1"}}},
		{"a real stands beside the sum of a body that no path orders", "with y as (select g, max(x) as z, sum(x) as s from " + nested + " group by g) select g, z + 0.0, s from y order by g", []string{"1,real 1e+100,real 1", "2,real 0.5,real 0.5"}, [][]string{{"1,real 1e+99,real 1", "2,real 0.5,real 0.5"}}},
	} {
		t.Run("should take SQLite's rows for the order of s4ql alone where "+test.name, func(t *testing.T) {
			got := d.i.query(test.src)
			is.Equal(t, "", got.err)
			is.EqualSlice(t, test.rows, got.rows)
			is.True(t, got.String() != d.o.run(t, test.src).String())
			c := stmttest.Call{Src: test.src, Query: true}
			is.Equal(t, "", judgeText(t, d.o, c, stmtOf(test.src), got))
			for _, rows := range test.wrong {
				got.rows = rows
				is.True(t, judgeText(t, d.o, c, stmtOf(test.src), got) != "", fmt.Sprint(rows))
			}
		})
	}
}

// The rows before a sum that overflows are held to the sums that SQLite would give if it did not.
func TestJudgeText_sumOverflow(t *testing.T) {
	d := newDuo(t, 0, "create table p (k int primary key, g int, n int, r real) strict, without rowid",
		"insert into p values (1, 1, 9007199254740993, 0.5), (2, 1, 9007199254740992, 0.25), (3, 2, -5, 1.0), (4, 3, 9223372036854775807, 1.0), (5, 3, 1, 1.0), (6, 4, 1, 1.0)")
	const src = "select g + 0 as h, sum(n), sum(r) from p group by g + 0 order by g + 0"
	c := stmttest.Call{Src: src, Query: true}
	got := d.i.query(src)
	is.Equal(t, "1/1: integer overflow", got.err)
	is.EqualSlice(t, []string{"1,18014398509481985,real 0.75", "2,-5,real 1"}, got.before)
	is.Equal(t, "", judgeText(t, d.o, c, stmtOf(src), got))
	for _, before := range [][]string{
		{"1,18014398509481984,real 0.75"},
		{"2,-5,real 1"},
		{got.before[0], got.before[1], "3,null,real 2"},
		{got.before[0], got.before[1], "4,1,real 1"},
	} {
		got.before = before
		is.True(t, strings.Contains(judgeText(t, d.o, c, stmtOf(src), got), "before its error"), fmt.Sprint(before))
	}
}

// The group of a body shows a column of its GROUP BY as the row of its last min or max has it.
func TestEngine_groupOfBody(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, g int, a int, b int, r real) strict, without rowid",
		"insert into t values (1, 1, 2, 2, -1.0), (2, 1, 1, 3, 1.0), (3, 1, 3, 1, 1.0), (4, 2, null, 5, 1.0), (5, 2, null, 4, -1.0), (6, 3, 1, 1, 1.0), (7, 3, 2, 2, -1.0)",
	}
	for _, body := range []string{
		"select k, g, a, b, r * 0.0 as z from t",
		"select distinct k, g, a, b, r * 0.0 as z from t",
		"select k, g, a, b, r * 0.0 as z from t order by k desc limit 100",
		"select k, g, a, b, r * 0.0 as z from t where g < 3 union all select k, g, a, b, r * -0.0 from t where g = 3",
		"select k, g, a, b, r * 0.0 as z from t union select k, g, a, b, r * 0.0 from t",
		"select k, g, max(a) as a, max(b) as b, max(r * 0.0) as z from t group by k, g",
		"select k, g, a, b, r * 0.0 as z, count(*) over () as n from t",
	} {
		d := newDuo(t, 0, setup...)
		for _, list := range []string{
			"select z, max(a) from q group by z",
			"select z, min(a) from q group by z",
			"select z, z, min(b), cast(z as text) from q group by z",
			"select g, z, max(b) from q group by g, z order by g",
			"select z, g, max(b + 0) from q group by z, g order by g",
			"select z, max(a), min(b) from q group by z",
			"select z, min(b), max(a) from q group by z",
			"select z, min(b), max(a), min(b) from q group by z",
			"select z, max(a) from q group by z having min(b) > 0",
			"select z, max(a) from q group by z order by min(b), z",
			"select z, max(a) from q group by z having max(b) > 0 order by min(b), z",
			"select g, z from q group by g, z having max(b) > 0 order by g",
			"select g, z from q group by g, z order by max(b), g, z",
			"select z, count(*), sum(b), avg(a) from q group by z",
			"select z, count(*) over (), max(a) from q group by z",
			"select g, z, z * 1.0, count(*) over (), max(b) from q group by g, z order by g",
			"select z * 1.0, z, count(*) over (), max(a), min(b) from q group by z * 1.0, z",
			"select g, z, max(b) from q group by g, z, b + 0 order by g, z, b + 0",
		} {
			src := "with q as (" + body + ") " + list
			t.Run("should give the zeros of SQLite for "+src, func(t *testing.T) {
				want := d.o.run(t, src)
				is.Equal(t, "", want.err)
				for seed := range uint64(4) {
					d.i.e.SetSeed(seed)
					is.Equal(t, want.String(), d.i.queryValues(src, nil).String())
				}
			})
		}
	}

	// SQLite sorts an arm of a compound, reads the terms from two rows, or takes two calls or two terms for other ones.
	for _, src := range []string{
		"select z * 1.0, min(k), max(k), min(k2) from (select k, k as k2, r * 0.0 as z, 1 as one from t) group by z * 1.0",
		"select z, z * 1.0, min(k), max(k), min(k2) from (select k, k as k2, r * 0.0 as z, 1 as one from t) group by z",
		"select z * b, count(*) over (), max(a) from (select a, b, r * 0.0 as z from t) group by z * b, z",
		"select z * r, count(*) over (), max(x), min(k), max(y) from (select k, r, k * 0.0 as z, k * 1.0 as x, k * 1.00 as y from t) group by z * r, z",
		"select r * 0.0 as z, max(a) from t group by r * 0.0 union select 5.0, 1",
		"select z, max(a) from (select a, r * 0.0 as z from t) group by z union select 5.0, 1",
		"select 5.0, 1 union select z * 1.0, max(a) from (select a, r * 0.0 as z from t) group by z * 1.0",
		"select z from (select r * 0.0 as z, max(a) as m from t group by r * 0.0 union all select 5.0, 1 order by z, m limit 5)",
		"select z * r, max(k), count(*) over () from (select k, r, r * 0.0 as z from t) group by z, z * r",
		"select z, max(k) from (select k, r * 0.0 as z, k - k as x, k - k as y from t) group by z, x, y order by z, x",
		"select r * 0.0 as z, max(a) from t group by z union select 5.0, 1",
		"select z, min(k), max(k), min(k2) from (select z, m as k, m as k2, 1 as one from (select r * 0.0 as z, k as m from t group by r * 0.0, k)) group by z",
		"select z, min(k), max(k), min(k2) from (select z, k, k as k2, 1 as one from (select max(r * 0.0) as z, k from t group by k)) group by z",
		"select q.z, max(q.k), count(*) over () from (select k, r * 0.0 as z from t) as q join t on t.k = q.k group by q.z",
		"select z, z2, max(a) from (select a, r * 0.0 as z, r * 0.0 as z2 from t) group by z, z2",
		"select coalesce(r, 0.0), max(k) from t group by coalesce(r, 0.0) union select 5.0, 1",
		"select z, max(b), min(a) from (select r as z, k as a, (select t2.a from t as t2 where t2.k = t.k) as b from t) group by z union select 5.0, 1, 1",
		"select max(r, 0.0) as x, max(k) from t group by x union select 5.0, 1",
		"select r * 0.0 - 0 as x, max(k) from t group by x union select 5.0, 1",
		"select r * 0.0 - 0.0 as x, max(k) from t group by x union select 5.0, 1",
		"select r * 0.0 - k as x, max(k) from t group by x union select 5.0, 1",
		"select case when a > 1 then r else 0.0 end as x, max(k) from t group by x union select 5.0, 1",
	} {
		t.Run("should refuse "+src, func(t *testing.T) {
			d := newDuo(t, 0, setup...)
			is.Equal(t, "", d.o.run(t, src).err)
			got := d.i.queryValues(src, nil)
			is.Equal(t, "not supported", got.err)
			is.Equal(t, 0, len(got.rows))
			is.True(t, strings.Contains(got.message, "GROUP BY of a real that can be both 0.0 and -0.0 beside MIN or MAX"), got.message)
		})
	}

	t.Run("should give a column of a body as the row of the max has it, and a computed one of the first row in its last place, where SQLite does, in an arm too", func(t *testing.T) {
		d := newDuo(t, 0, setup...)
		for _, src := range []string{
			"select z, max(a) from (select a, r * 0.0 as z, 1 as one from t) group by z",
			`select "z:1", max(k) from (select r as z, r * 0.0 as z, r as "z:1", k, 1 as one from t) group by "z:1"`,
			"select z, max(a) from (select a, z from (select a, r * 0.0 as z, 'x' as one from t) where one = 'x') group by z",
			"with q (a, z, one) as (select a, r * 0.0, 1 from t) select z, max(a) from q group by z",
			"select z, max(a) from (select a, z, 1 as one from (select distinct a, k, r * 0.0 as z from t)) where one = 1 group by z",
			"select z, max(k) from (select k, r * 0.0 as z, 1 as one from t) group by 1",
			"select z, max(k), count(*) over () from (select k, r * 0.0 as z from t) group by z",
			"select z, z, max(k) from (select k, r * 0.0 as z from t order by k limit 9) as y group by z",
			"select z, max(a) from (select a, r * 0.0 as z, 1 as one from t) group by z having z > -1.0 order by z",
			"select z, max(k) from (select k, z, 1 as one from (select k, r as z from t union all select k, r * 0.0 from t)) group by z",
			"select z, max(k) from (select k, cast(cast(r * 0.0 as text) as real) as z, 1 as one from t) group by z",
			"select z, max(k) from (select k, r * 0.0 as z from t order by k limit 10) group by z union all select 2.0, 3",
			"select z, max(a) from (select distinct a, k, r * 0.0 as z from t) group by z union select 2.0, 3 order by 1",
			"select g, max(k) from (select g, k, 1 as one from t) group by g",
			"select r, max(k) from (select r, k, 1 as one from (select r, k, 'x' as one from t)) group by r",
			"select r, max(m) from (select r, m, 'x' as one from (select r, max(k) as m, min(k) as n, count(*) as c, sum(a) as s, avg(a) as v from t group by r)) group by r",
			"select r * 0.0, max(k) from t group by r * 0.0 union all select 5.0, 1",
			"select z, m from (select r * 0.0 as z, max(k) as m from t group by r * 0.0 union all select 5.0, 1) order by m desc",
			"select cast(a as real) as x, max(k) as k from t group by x union select r, k from t",
			"select abs(r) as x, max(k) from t group by x union select 5.0, 1",
			"select total, max(latest) from (select total, latest, 'x' as kind from (select g, max(k) as latest, sum(r) as total from t group by g)) group by total",
			"select -(r * 0.0) as x, max(k) from t group by x union select 5.0, 1",
			"select r - 1.0 as x, max(k) from t group by x union select 5.0, 1",
			"select r * 0.0 - 1 as x, max(k) from t group by x union select 5.0, 1",
			"select x, min(a), max(k), min(b), x from (select k, k as a, k as b, r * 0.0 - 2 as x from t) group by x",
			"select z, max(k) from (select z, k, 1 as one from (select g, max(k) as k, sum(r * -0.0) as z from t group by g)) group by z",
			"select k = null, max(k) from t group by k = null union select 5, 1",
			"select g * 2, max(k) from (select g, k, 1 as one from t) group by g * 2 union all select g + 0, min(k) from t group by g + 0",
		} {
			is.Equal(t, d.o.run(t, src).String(), d.i.queryValues(src, nil).String())
		}
	})
}

// otherSumKind counts the sums that SQLite gives to the bit on another path.
const otherSumKind = "a sum that SQLite gives on another path"

// ordersOtherwise gives why the engine's answer got for the select s with the text src, which sums, is not SQLite's
// answer text, or "" where it should be: SQLite gives got to the bit on one of [pathAnswers], or s sums the rows of a
// body with a window, which SQLite gives in the order of the window, and s4ql in that of the table, which no path
// changes, and the two answers differ in reals alone, or in an integer overflow. The model has the engine's order in
// both.
func ordersOtherwise(t testing.TB, o *oracle, src string, args []any, s *stmt.Select, got, text answer) string {
	t.Helper()
	if lower := strings.ToLower(src); !strings.Contains(lower, "sum(") && !strings.Contains(lower, "avg(") {
		return ""
	}
	if sumsOtherwise(t, o, src, args, s, got) {
		return otherSumKind
	}
	const overflow = "1/1: integer overflow"
	if got.err != overflow && text.err != overflow && withoutReals(got, sumsOf(s)) != withoutReals(text, sumsOf(s)) {
		return ""
	}
	for _, arm := range stmttest.Arms(s) {
		for arm.Body != nil {
			body := arm.Body.Select
			// [pathAnswers] has the answer for a body of one table or two, and a LIMIT has an order of its own.
			exact := (windowOfTables(body) || body.Limited()) && !arm.Compound && !body.Compound
			if arm = body; numbered(arm) && !exact {
				return "a sum over a body that SQLite orders by its window"
			}
		}
	}
	return ""
}

// windowOfTables reports whether the body has a window function over the rows of one table or of a join of two, and no
// clause that orders them or leaves some out after it.
func windowOfTables(body *stmt.Select) bool {
	return stmttest.HasWindow(body) && !body.Limited() && body.OrderBy == nil && body.GroupBy == nil && body.Table.Raw != "" && body.Body == nil && len(body.Joins) < 2 && !body.JoinsBody()
}

// numbered reports whether the select s has a row_number, whose ORDER BY can order its rows.
func numbered(s *stmt.Select) bool {
	return slices.ContainsFunc(s.Results, func(r stmt.ResultColumn) bool {
		e := r.Value.Expression
		return e.Kind == stmt.ExprWindow && e.Window.Function == stmt.WindowRowNumber
	})
}

// sumsOf gives the columns of the rows of s that have a sum, or the value of a column of a body with one, by their
// positions, or nil where the text does not say which.
func sumsOf(s *stmt.Select) []int {
	results, _ := summedResults(s)
	if results == nil {
		return nil
	}
	sums := []int{}
	for i, r := range results {
		if r.sum {
			sums = append(sums, i)
		}
	}
	return sums
}

// summed is a result column with its name in lower case, and whether a sum, an average, or a scalar subquery is in its
// value.
type summed struct {
	name string
	sum  bool
}

// summedResults gives the result columns of s, or nil for a * that does not say how many it stands for, and then the
// names of those that have a sum.
func summedResults(s *stmt.Select) (results []summed, unplaced []string) {
	// A name of two bodies has a sum where one of them does.
	names := map[string]bool{}
	for _, b := range s.Bodies() {
		if b == nil {
			continue
		}
		inner, more := summedResults(b.Select)
		for _, name := range more {
			names[name] = true
		}
		for _, arm := range b.Arms {
			other, _ := summedResults(arm.Select)
			if len(other) != len(inner) {
				inner = nil
			}
			for i := range inner {
				inner[i].sum = inner[i].sum || other[i].sum
			}
		}
		for i, r := range inner {
			if i < len(b.Columns) {
				r.name = strings.ToLower(b.Columns[i].Value)
				inner[i] = r
			}
			names[r.name] = names[r.name] || r.sum
		}
		if inner == nil && (b.Arms != nil || b.Columns != nil) {
			// Any of the names can be that of a sum.
			names["*"] = true
		}
		if s.Joins == nil {
			results = inner
		}
	}
	if s.Compound {
		return results, slices.Collect(maps.Keys(names))
	}
	adds := func(n stmt.Name) bool { return names["*"] || names[strings.ToLower(n.Value)] }
	var has func(e stmt.Expression) bool
	has = func(e stmt.Expression) bool {
		return addsIn(e) || e.Kind == stmt.ExprSubquery || e.Kind == stmt.ExprColumn && adds(e.Column) || slices.ContainsFunc(e.Operands, has)
	}
	list := s.Results
	if list == nil && s.Columns == nil {
		list = []stmt.ResultColumn{{Star: true}}
	}
	for _, n := range s.Columns {
		list = append(list, stmt.ResultColumn{Column: n})
	}
	all, placed := []summed{}, true
	for _, r := range list {
		c := summed{name: strings.ToLower(cmp.Or(r.Alias.Value, r.Column.Value, r.Text)), sum: has(r.Value.Expression)}
		switch {
		case r.Star:
			for name, sum := range names {
				if sum {
					unplaced = append(unplaced, name)
				}
			}
			placed = placed && results != nil
			all = append(all, results...)
			continue
		case r.Column.Raw != "":
			c.sum = adds(r.Column)
		}
		all = append(all, c)
		if c.sum {
			unplaced = append(unplaced, c.name)
		}
	}
	if !placed {
		return nil, unplaced
	}
	return all, nil
}

func addsIn(e stmt.Expression) bool {
	return e.Aggregate == stmt.AggSum || e.Aggregate == stmt.AggAvg || slices.ContainsFunc(e.Operands, addsIn)
}

// withoutReals gives the text of the answer a with one word for every real in the columns at the positions, or in every
// column if they are nil.
func withoutReals(a answer, columns []int) string {
	b := a
	b.rows = nil
	for _, row := range a.rows {
		values := rowValue.FindAllString(row, -1)
		for i, v := range values {
			if strings.HasPrefix(v, "real ") && (columns == nil || slices.Contains(columns, i)) {
				values[i] = "real"
			}
		}
		b.rows = append(b.rows, strings.Join(values, ","))
	}
	return b.String()
}

func TestOrdersOtherwise(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{
		"create table t (k int primary key, r real not null) strict, without rowid",
		"insert into t values (1, 1e100), (2, 0.5), (3, -1e100)",
	} {
		is.Equal(t, "", o.run(t, src).err, src)
	}
	const window = "a sum over a body that SQLite orders by its window"
	for _, test := range []struct {
		name, src, row, expected string
	}{
		{"should take a real that the order of a window decides", "select count(*), sum(n), SUM(r) from (select a.k, b.r, row_number() over (order by b.r, a.k) as n from t as a join t as b on b.k = a.k join t as c on c.k = a.k)", "3,6,real 0.25", window},
		{"should refuse a real over the window of a join that no order of its loops gives", "select count(*), sum(n), SUM(r) from (select a.k, b.r, row_number() over (order by b.r, a.k) as n from t as a join t as b on b.k = a.k)", "3,6,real 0.25", ""},
		{"should refuse another count beside a real over a window", "select count(*), sum(n), sum(r) from (select a.k, b.r, row_number() over (order by b.r, a.k) as n from t as a join t as b on b.k = a.k)", "2,6,real 0.25", ""},
		{"should refuse another sum of integers over a window", "select count(*), sum(n) from (select k, row_number() over (order by k) as n from t)", "3,7", ""},
		{"should take the sum of a body with a window function in the order of its table", "select sum(r) from (select r, row_number() over (order by r) as n from t)", "real 0.5", "a sum that SQLite gives on another path"},
		{"should refuse another real of a body with a LIMIT", "select sum(n), max(r) from (select k, r, row_number() over (order by k) as n from t order by k limit 3)", "6,real 0.25", ""},
		{"should take a real over a window of a named body", "with q as (select k, r from t) select sum(r) from (select r, row_number() over (order by k desc) as n from q)", "real 0.25", window},
		{"should refuse a real that no order of the table gives", "select sum(r) from (select r, row_number() over (order by r) as n from t)", "real 0.25", ""},
		{"should refuse another real over a window that orders nothing", "select sum(r) from (select r, count(*) over () as n from t)", "real 0.25", ""},
		{"should refuse another real without a window", "select sum(r) from (select distinct k, r from t)", "real 0.25", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := o.run(t, test.src)
			is.Equal(t, "", text.err)
			got := text
			got.rows = []string{test.row}
			is.Equal(t, test.expected, ordersOtherwise(t, o, test.src, nil, stmtOf(test.src).(*stmt.Select), got, text))
		})
	}
}

// SQLite makes an inner join of a left join whose rows of NULLs a later condition drops, and reads its tables in an
// order of its own then, also before a cross join.
func TestOrdersOtherwise_leftJoin(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{
		"create table a (k int primary key, g int) strict, without rowid",
		"create index a_g on a (g)",
		"create table b (k int primary key, g int, r real) strict, without rowid",
		"create index b_g on b (g, k desc)",
		"insert into a values (1, null), (2, 1), (3, 1), (4, 1)",
		"insert into b values (1, 1, 1e308), (2, 1, -1e308)",
	} {
		is.Equal(t, "", o.run(t, src).err, src)
	}
	for _, src := range []string{
		"select avg(b.r) from a as a left join b as b on b.g = a.g join a as c on c.k = b.k where a.g = 1",
		"select avg(q.r) from (select b.r from a as a left join b as b on b.g = a.g where a.g = 1 and (b.k + 1) * 2 > 0) as q",
	} {
		s := stmtOf(src).(*stmt.Select)
		text := o.run(t, src)
		is.Equal(t, "real -Inf", strings.Join(text.rows, ","), src)
		got := text
		got.rows = []string{"real 0"}
		is.Equal(t, "a sum that SQLite gives on another path", ordersOtherwise(t, o, src, nil, s, got, text), src)
		got.rows = []string{"real 0.5"}
		is.Equal(t, "", ordersOtherwise(t, o, src, nil, s, got, text), src)
	}
}

func TestUnionsApart(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"should make the arms up to the last UNION a body, also under an ORDER BY of the names of the first arm",
			"select z from (select 1 as z union select 2 union all select 3 as z order by z limit 3) as q",
			"select z from (select * from (select 1 as z union select 2) union all select 3 as z order by z limit 3) as q"},
		{"should leave a compound whose ORDER BY can mean another column with fewer arms",
			"select b from (select 1 as a, 2 as b union select 2 as x, 1 as y union all select 3 as y, 4 as x order by x, y limit 1) as q",
			"select b from (select 1 as a, 2 as b union select 2 as x, 1 as y union all select 3 as y, 4 as x order by x, y limit 1) as q"},
	} {
		t.Run(c.name, func(t *testing.T) {
			is.Equal(t, c.want, unionsApart(c.src, stmtOf(c.src).(*stmt.Select)))
		})
	}
}

func TestKeepLeft(t *testing.T) {
	t.Run("should write the columns of a left join in a call, and leave a literal that looks like one", func(t *testing.T) {
		src := "select sum(r) from (select 'x, b.g, it''s from ' as s, b.r from a as a left join b as b on b.g = a.g where b.g > 0 and a.s = 'b.g') as q"
		want := "select sum(r) from (select 'x, b.g, it''s from ' as s, coalesce(b.r, null) as r from a as a left join b as b on b.g = a.g where coalesce(b.g, null) > 0 and a.s = 'b.g') as q"
		is.Equal(t, want, keepLeft(src))
	})
}

// The condition that drops the rows of NULLs can also stand around the body that has the left join, on a name that the
// body gives the column.
func TestOrdersOtherwise_leftJoinInBody(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{
		"create table a (k int primary key, g int) strict, without rowid",
		"create index a_g on a (g)",
		"create table b (k int primary key, g int, r real) strict, without rowid",
		"create index b_g on b (g)",
		"insert into a values (0, 1), (1, null), (2, 1), (4, 1), (5, 2), (7, 1)",
		"insert into b values (0, 1, -2e10), (1, 2, -2e10), (2, 1, 1e100), (3, 1, -1e100), (4, 1, 0.3)",
		"create table c (k int primary key, g int, i int) strict, without rowid",
		"create index c_g on c (g)",
		"insert into c values (0, 1, 9223372036854775807), (1, 1, -9223372036854775807)",
	} {
		is.Equal(t, "", o.run(t, src).err, src)
	}
	// The order of SQLite's inner join adds the largest integer of each row of a first, and overflows.
	overflows := "select sum(i) as n from (select b.i, b.g from a as a left join c as b on b.g = a.g) as q where g = 1"
	is.Equal(t, "1/1: integer overflow", o.run(t, overflows).err)
	is.Equal(t, "a sum that SQLite gives on another path", ordersOtherwise(t, o, overflows, nil, stmtOf(overflows).(*stmt.Select),
		answer{columns: columnsOf(t, o, overflows), rows: []string{"0"}}, o.run(t, overflows)))
	for _, src := range []string{
		"select sum(r) from (select k, g, r from (select a.k, b.g, b.r from a as a left join b as b on b.g = a.g) as q1) as q2 where g = 1 group by g",
		"with q as (select b.r, b.g from a as a left join b as b on b.g = a.g) select sum(r) from q where g = 1 group by g",
		"select sum(r) from (select b.r, b.g as n from a as a left join b as b on b.g = a.g) as q where n = 1 group by n",
		"select g, sum(r) from (select b.r, b.g from a as a left join b as b on b.g = a.g) as q where g = 1 group by g",
	} {
		s := stmtOf(src).(*stmt.Select)
		text := o.run(t, src)
		is.True(t, len(text.rows) == 1 && strings.HasSuffix(text.rows[0], "real 0"), src)
		got := text
		got.rows = []string{strings.Replace(text.rows[0], "real 0", "real -7.999999999879999e+10", 1)}
		is.Equal(t, "a sum that SQLite gives on another path", ordersOtherwise(t, o, src, nil, s, got, text), src)
		got.rows = []string{strings.Replace(text.rows[0], "real 0", "real 0.5", 1)}
		is.Equal(t, "", ordersOtherwise(t, o, src, nil, s, got, text), src)
	}
}

// judgeDraws compares the answer got of the engine to the call c of the select s, whose aggregates call randomblob,
// with want, that of SQLite: a select of which SQLite computes two at once is refused at the second, and the others give its rows.
func judgeDraws(c stmttest.Call, s *stmt.Select, got, want answer, count func(string)) string {
	at := stmttest.SharesDraw(s)
	switch {
	case at >= 0 && (got.err != "not supported" || !strings.HasSuffix(got.message, fmt.Sprintf("(at offset %v)", at))):
		return fmt.Sprintf("%q: the engine gives %v (%v), and SQLite computes the aggregate at %v with another", c.Src, got, got.message, at)
	case at >= 0 && slices.ContainsFunc(want.rows, func(row string) bool { return drewTwice(c.Src, row) }):
		return fmt.Sprintf("%q: SQLite computes the aggregate at %v for itself: %v", c.Src, at, want)
	case at < 0 && got.String() != want.String():
		return fmt.Sprintf("%q: the engine gives %v, and SQLite %v", c.Src, got, want)
	case at < 0 && count != nil:
		count("two aggregates of randomblob that SQLite computes one by one")
	}
	return ""
}

// drewTwice reports whether the row that SQLite gives for src, whose last two columns are what two aggregates of
// randomblob drew, or whether the two are equal and a count, shows that they are two draws.
func drewTwice(src, row string) bool {
	columns := strings.Split(row, ",")
	if len(columns) < 2 {
		return false
	}
	x, y := columns[len(columns)-2], columns[len(columns)-1]
	if strings.Contains(src, ")) = ") {
		return x == "0"
	}
	return x != y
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

// sumsWhole reports whether the rows got are those that SQLite gives for the text src with the arguments args where it
// adds each sum of integers in a way that does not overflow.
func (o *oracle) sumsWhole(t testing.TB, src string, args []any, got answer) bool {
	t.Helper()
	r, err := stmttest.Raise(src, 0)
	is.NotError(t, err, src)
	want := o.trial(t, r.Text(stmttest.RaisedForm{Hard: []int{}, AsPlanned: true, Totals: true}), args, false)
	return want.err == "" && slices.Equal(slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(got.rows)))
}

func TestOracle_sumsWhole(t *testing.T) {
	o := newOracle(t)
	for _, src := range []string{"create table t (k int primary key, g int, h int, r real) strict, without rowid",
		"insert into t values (1, 1, 5, 0.5), (2, 1, 6, 0.25), (3, 2, 9223372036854775807, null), (4, 2, 1, null)"} {
		is.Equal(t, "", o.run(t, src).err)
	}
	// SQLite sorts the groups by g after it has summed them.
	const src = "select g, sum(h), sum(r), sum(h + ?) from t group by g order by g + 0 limit 1"
	for _, c := range []struct {
		name string
		rows []string
		want bool
	}{
		{"should take the rows before the group that overflows", []string{"1,11,real 0.75,13"}, true},
		{"should refuse another sum", []string{"1,12,real 0.75,13"}, false},
		{"should refuse a row more", []string{"1,11,real 0.75,13", "1,11,real 0.75,13"}, false},
		{"should refuse no row", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			is.Equal(t, c.want, o.sumsWhole(t, src, []any{int64(1)}, answer{rows: c.rows}))
		})
	}
}

// sumsOtherwise reports whether SQLite gives the answer got for the text src of the select s on one of [pathAnswers].
func sumsOtherwise(t testing.TB, o *oracle, src string, args []any, s *stmt.Select, got answer) bool {
	t.Helper()
	for _, a := range pathAnswers(t, o, src, args, s) {
		if a.String() == got.String() {
			return true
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
	prefix, what := p.refusalKindOf(c), "select over a body"
	if stmttest.Compounds(s) {
		what = "compound select"
	}
	return p.checkModel(c, prefix, what, func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		return judgeBody(p.t, p.o, c, s, got, event, forced, count)
	})
}

// checkBody runs the call c of the select s over a body, or of the join of one, which no profile wrote for the model: its
// text judges it, as [judgeText] says.
func (p *pair) checkBody(c stmttest.Call, s *stmt.Select) string {
	t := p.t
	t.Helper()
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
	p.prev, _ = p.o.changes(t)
	if a.err == "not supported" && p.correlated {
		return judgeLateral(c, a, func(kind string) { p.count("correlated: " + kind) })
	}
	if failure := p.unmodelled(c, a); failure != "" {
		return failure
	}
	if a.err == "" {
		p.count("cte: select over a body outside its profile")
		if p.correlated && c.Follows != "" {
			p.count("correlated: follows a refusal: " + c.Follows)
		}
	}
	return ""
}

func TestPair_checkBody(t *testing.T) {
	t.Run("should take malformed JSON in a row or a column of a body that SQLite does not compute", func(t *testing.T) {
		p := newPair(t, newInstance(t, engine.Options{}), tally{})
		for _, src := range []string{
			"create table j1 (k int primary key, d text) strict, without rowid", "insert into j1 values (1, '{\"a\":1}'), (6, '{\"a\"')",
			"create table ts (k int primary key) strict, without rowid", "insert into ts values (1), (2)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}))
		}
		for _, src := range []string{
			"select t.k from ts as t left join (select k, d -> '$.a' as v from j1) as x on x.k = t.k",
			"select t.k, x.v from ts as t left join (select k, d -> '$.a' as v from j1) as x on x.k = t.k",
			"select t.k from ts as t join (select k, d -> '$.a' as v from j1 order by k limit 5) as x on x.k = t.k",
			"select k from (select k, d -> '$.a' as v from j1 order by k limit 5) as x",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}))
		}
	})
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
