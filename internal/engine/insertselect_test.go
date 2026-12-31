package engine_test

import (
	"errors"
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

// selectDuo has the tables of the tests of an insert of the rows of a select: a source s, a target t with a default of each
// kind and a unique column, and a copy c of s.
func selectDuo(t *testing.T, limit int) *duo {
	t.Helper()
	return newDuo(t, limit,
		"create table s (k int primary key, a int, r real, x text, b blob) strict, without rowid",
		"create index sa on s (a)",
		"create table c (k int primary key, a int, r real, x text, b blob) strict, without rowid",
		"create table t (k int primary key, a int not null default 7, u int unique, x text default (lower('ABC')), r real) strict, without rowid",
		"create table g (x text primary key, n int not null) strict, without rowid",
		"insert into s values (1, 10, 1.5, 'a', x'01'), (2, 10, 3.0, 'b', null), (3, null, null, null, x''), (4, 20, 0.5, 'a', x'02')",
	)
}

func TestEngine_insertSelect(t *testing.T) {
	t.Run("should insert the rows of every form of select, as SQLite does", func(t *testing.T) {
		d := selectDuo(t, 0)
		for _, src := range []string{
			"insert into c select * from s",
			"insert into c (k) select k + 10 from s",
			"insert into c (x, k) select x, k + 20 from s where a = 10",
			"insert into t (k, a) select k, k from s",
			"insert into t (a, k) select k, k + 10 from s order by k desc limit 2",
			"insert into g select x, count(*) from s where x is not null group by x",
			"insert into g select 'z', 1",
			"insert into g select 'y', max(n) from g",
			"insert into c (k, x) select s.k + 30, g.x from s join g on g.x = s.x",
			"insert into c (k, x) select s.k + 40, g.x from s left join g on g.x = s.x and g.n > 1",
			"insert into c (k, a) select distinct a + 100, 1 from s where a is not null",
			"insert into c (k, a) select k + 200, a from s union all select k + 300, a from s",
			"insert into c (k, a) select a + 400, 1 from s where a is not null union select 410, 1",
			"with y as (select k from s where k > 2) insert into c (k) select k + 500 from y",
			"insert into c (k) with y as (select k from s where k > 2) select k + 600 from y",
			"with y as (select k from s) insert into c (k) with y as (select 700 as k) select k from y",
			"with y as (select a, count(*) as n from s group by a) insert into c (k, a) select n + 800, a from y where a is not null and n > 1",
			"insert into c (k, a) select k + 900, row_number() over (order by k desc) from s",
			"insert into c (k, a) select k + 1000, (select max(n) from g where g.x = s.x) from s",
			"insert into c (k) select k + 1100 from s where exists (select * from g where g.x = s.x)",
			"insert into c (k) select k + 1200 from (select k from s where a = 10 order by k limit 1)",
			"insert into c (k) select k + 1300 from s where k in (select a / 10 from s)",
			"insert into c (k, x, b) select k + 1400, upper(x), cast(x as blob) from s",
			"insert into c select * from s where 1 = 2",
			"insert into c select * from c where k > 100000",
		} {
			d.run(src).ok()
			d.same()
		}
		d.run("insert into c (k, x) select k + ?, ? from s where a = ? order by k limit ?", int64(5000), "p", int64(10), int64(1)).ok()
		d.same()
	})

	t.Run("should not read a row that the statement inserted, also where the select reads the table of the insert", func(t *testing.T) {
		d := selectDuo(t, 0)
		for _, src := range []string{
			"insert into s (k, a) select k + 10, a from s",
			"insert into s (k, a) select k + 100, a from s where a = 10",
			"insert into s (k, a) select k - 1000, a from s where k > 100",
			"insert into s (k) select count(*) + 5000 from s",
			"insert into s (k) select max(k) + 1 from s",
			"insert into s (k) select k + 10000 from s where not exists (select * from s as o where o.k = s.k + 10000)",
			"insert into s (k, a) select p.k + 20000, q.k from s as p join s as q on q.k = p.a",
			"with y as (select k from s order by k limit 3) insert into s (k) select k + 30000 from y union all select k + 40000 from s where k < 4",
		} {
			d.run(src).ok()
			d.same()
		}
	})

	t.Run("should fail with SQLite's errors of the names in its order, and refuse none of them", func(t *testing.T) {
		d := selectDuo(t, 0)
		for _, src := range []string{
			"insert into nope (zz) select zz from nope2",
			"insert into t (zz) select zz from nope2",
			"insert into t select zz from nope2",
			"insert into t select zz from s",
			"insert into t select k from s",
			"insert into t select * from s where zz = 1",
			"insert into t (k, a) select k from s",
			"insert into t (k) select * from s",
			"insert into t (k) select k from s where true on conflict (zz) do nothing",
			"insert into t (k) select k from s where true on conflict (a) do nothing",
			"insert into t (k) select k from s where true on conflict (k) do update set zz = 1",
			"insert into t (k) select k from s where true on conflict (k) do update set a = excluded.zz",
			"insert into t (k) select k from s where true on conflict (k) do update set a = s.a",
			"insert into t (k) select k from s returning zz",
			"insert into t (k) select k from s returning s.k",
			"insert into t (k, a) select k from s returning zz",
			"with y as (select * from z), z as (select * from y) insert into nope select * from y",
			"with y as (select * from z), z as (select * from y) insert into t select * from y",
			"with y as (select * from z), z as (select * from y) insert into t (zz) select * from y",
			"with y as (select 1), Y as (select 2) insert into nope select * from y",
			"with y as (select k from s where k in (1" + strings.Repeat(", 1", 250) + ")), y as (select 2) insert into nope select 1",
			"insert into nope select 1 limit 1 union select 2",
			"insert into t (k) select k from s group by zz",
			"insert into t (k) select k, a from s union select k from s",
			"insert into t (k) select max(k) from s where max(k) > 1",
		} {
			is.True(t, d.run(src).got.err != "", src)
		}
		d.same()
	})

	t.Run("should insert values out of JSON, and fail with the error of one before a row is written", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("create table j (k int primary key, d text) strict, without rowid").ok()
		d.run(`insert into j values (1, '{"a":1,"b":"x"}'), (2, '{"a":2}'), (3, null), (4, '{"a":[1,2]}')`).ok()
		for _, src := range []string{
			"insert into c (k, x) select k + 100, d -> '$.a' from j",
			"insert into c (k, x) select k + 200, cast(d ->> '$.b' as text) from j",
			"insert into c (k, a) select k + 300, cast(d ->> '$.a' as int) from j where k < 4",
			"insert into c (k, x) select k, d -> '$.a' from j where true on conflict (k) do update set x = excluded.x",
		} {
			d.run(src).ok()
			d.same()
		}
		for src, want := range map[string]string{
			"insert into c (k, a) select k + 400, cast(d ->> '$.a' as int) from j order by k": evaluationError,
			"insert into c (k, a) select k + 500, d -> '$.a' from j":                          "not supported",
			"insert into c (k, a) select k + 600, d ->> '$.a' from j":                         "not supported",
		} {
			got := d.i.execValues(src, nil)
			is.Equal(t, want, got.err, src)
			d.same()
		}
	})

	t.Run("should judge the foreign keys of the rows when the statement ends", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("create table n (k int primary key, up int references n (k), s int references s (k) on delete cascade) strict, without rowid").ok()
		const broken = "19/787: FOREIGN KEY constraint failed"
		for _, c := range []struct{ src, err string }{
			{"insert into n (k, s) select k, k from s order by k", ""},
			{"insert into n (k, s) select k + 10, k + 1 from s order by k", broken},
			{"insert into n (k, up) select k + 10, k from n order by k", ""},
			// The rows of one statement, a child before its parent and after it.
			{"insert into n (k, up) select k + 100, case when k < 12 then k + 101 end from n where k > 10 order by k", ""},
			{"insert into n (k, up) select k + 200, k + 199 from n where k > 100 order by k desc", broken},
			{"insert into n (k, up) select 300 + k, 301 from s order by k desc", ""},
			{"insert into n (k, up) select 400 + k, 405 from s", broken},
			{"insert into n (k, up) select 500, 501 union all select 501, 500", ""},
			{"insert into n (k, up) select k, 999 from n where true on conflict (k) do nothing", ""},
			{"insert into n (k, up) select k, 500 from n where k < 3 order by k on conflict (k) do update set up = excluded.up returning k, up", ""},
			{"insert into n (k, up) select k, 999 from n where k < 3 order by k on conflict (k) do update set up = excluded.up returning k", broken},
			{"insert into n (k) select null from s where k = 1", "19/1299: NOT NULL constraint failed: n.k"},
			{"insert into n (k, up) select k, 999 from n where k in (1, 2) order by k", "19/1555: UNIQUE constraint failed: n.k"},
			// A parent that other rows then reference.
			{"insert into s (k) select k + 1000 from s where k = 1", ""},
			{"insert into n (k, s) select k, k from s where k > 1000", ""},
			{"delete from s where k = 1001", ""},
		} {
			var got answer
			if strings.Contains(c.src, " returning ") {
				got = d.i.queryValues(c.src, nil)
				is.Equal(t, d.o.run(t, c.src).String(), got.String(), c.src)
				is.Equal(t, 0, len(got.before), c.src)
				changes, _ := d.o.changes(t)
				is.Equal(t, changes, d.i.changes, c.src)
			} else {
				got = d.run(c.src).got
			}
			is.Equal(t, c.err, got.err, c.src)
			d.same()
		}
	})

	t.Run("should take back every row where a row violates a constraint, and count no change", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("insert into t (k, u) values (3, 30)").ok()
		for _, src := range []string{
			"insert into t (k) select k from s order by k",
			"insert into t (k, a) select k + 10, a from s order by k",
			"insert into t (k, u) select k + 10, a from s order by k",
			"insert into t (k) select a from s where k = 3",
			"insert into c (k) select 1 from s",
			"insert into g (x) select x from s where x = 'b'",
		} {
			is.True(t, d.run(src).got.err != "", src)
			d.same()
		}
	})

	t.Run("should upsert its rows in the order of the select", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("insert into t (k, u, a) values (3, 10, 1)").ok()
		for _, src := range []string{
			"insert into t (k, a) select k, k * 10 from s where true on conflict do nothing",
			"insert into t (k, a) select k, 0 from s where true on conflict (k) do update set a = a + excluded.k",
			"insert into g select x, k from s where x is not null order by k on conflict (x) do update set n = n * 10 + excluded.n",
			"insert into g select x, k from s where x is not null order by k desc on conflict (x) do update set n = n * 10 + excluded.n where n < 1000",
			"insert into t (k, u) select k + 50, a from s where a is not null order by k desc on conflict (u) do nothing",
			"insert into t (k, u) select k + 60, 77 from s order by k on conflict (u) do update set a = excluded.k",
			"insert into g select x, count(*) from s where x is not null group by x on conflict (x) do nothing",
			"insert into g select 'b', 1 on conflict (x) do update set n = 5",
			"insert into g select s.x, 1 from s join t on t.k = s.k where s.x is not null on conflict (x) do nothing",
			"insert into g select x, k from s where x is not null union all select x, 1 from s where x is not null order by 2, 1 on conflict (x) do nothing",
		} {
			d.run(src).ok()
			d.same()
		}
	})

	t.Run("should give the rows of RETURNING as SQLite does, in the order of the select", func(t *testing.T) {
		d := selectDuo(t, 0)
		for _, src := range []string{
			"insert into t (k) select k from s order by k returning *",
			"insert into t (k, a) select k + 3, k from s order by k on conflict (k) do update set a = excluded.a returning k, a + 1 as b, x",
			"insert into t (k, a) select k, 1 from s order by k on conflict (k) do nothing returning k",
			"insert into t (k) select k + 100 from s where 1 = 2 order by k returning k",
			"insert into t (k) select max(k) + 300 from s returning k",
			"insert into t (k) select k + 400 from s where k = 3 returning k",
			"insert into t (k, a) select k + 500, a from s where a is not null order by a desc, k returning k",
			"insert into t (k, a) select k + 600, 1 from s union select k + 700, 2 from s order by 2 desc, 1 returning k, a",
			"insert into t (k, a) select a + 800, count(*) from s where a is not null group by a order by a desc returning *",
			"insert into t (k, a) select k + 1, k from s order by k desc on conflict (k) do update set a = excluded.a returning k, a",
			"with y as (select k + 200 as k from s) insert into t (k) select k from y order by k desc returning t.k, 'l'",
		} {
			got, want := d.i.queryValues(src, nil), d.o.run(t, src)
			is.Equal(t, want.err, got.err, src)
			is.Equal(t, want.columns, got.columns, src)
			is.EqualSlice(t, want.rows, got.rows, src)
			d.same()
		}
	})

	t.Run("should refuse RETURNING of the rows of a select that no ORDER BY puts in one order, through Exec and in a transaction too, and write nothing", func(t *testing.T) {
		d := selectDuo(t, 0)
		const (
			none = "SELECT of more than one row without ORDER BY"
			tie  = "SELECT with an ORDER BY that can tie"
		)
		for _, c := range []struct{ what, at, src string }{
			{none, "select k + 10", "insert into t (k) select k + 10 from s returning k"},
			{none, "select k + 10", "with y as (select k from s) insert into t (k) select k + 10 from y returning k"},
			{none, "select k + 10", "insert into t (k) with y as (select k from s) select k + 10 from y returning k"},
			{none, "select 1", "insert into t (k) select 1 union all select 2 returning k"},
			{none, "select k from s union", "insert into t (k) select k from s union select 9 returning k"},
			{none, "select k, 1", "insert into t (k, a) select k, 1 from s where true on conflict (k) do nothing returning k"},
			{none, "select a, count", "insert into t (k, a) select a, count(*) from s where a is not null group by a returning k"},
			{none, "select distinct", "insert into t (k) select distinct a from s where a is not null returning k"},
			{tie, "a returning", "insert into t (k, a) select k, 1 from s order by a returning k"},
			{tie, "a returning", "insert into t (k, a) select k, 1 from s where a = 10 order by a returning k"},
		} {
			for _, inTx := range []bool{false, true} {
				if inTx {
					d.begin()
				}
				d.refused(c.what, c.at, c.src)
				is.Equal(t, "not supported", d.i.exec(c.src).err, c.src)
				if inTx {
					d.end(false)
				}
			}
			d.same()
		}
		// Without RETURNING, no order shows.
		d.run("insert into t (k) select k + 10 from s").ok()
		d.run("insert into t (k, a) select k, 1 from s where true on conflict (k) do nothing").ok()
		d.same()
	})

	t.Run("should refuse a result column of another type than its column, naming the CAST that the insert then runs with", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("create table e (b blob primary key) strict, without rowid").ok()
		for _, c := range []struct{ src, err, cast string }{
			{"insert into t (k, x) select k, a from s", "result column 2 of the SELECT, of integers, for the column t.x of type TEXT (at offset 21)",
				"insert into t (k, x) select k, cast(a as text) from s"},
			{"insert into t (k, r) select k, a from s", "result column 2 of the SELECT, of integers, for the column t.r of type REAL (at offset 21)",
				"insert into t (k, r) select k + 10, cast(a as real) from s"},
			{"insert into t (k) select r from s", "result column 1 of the SELECT, of reals, for the column t.k of type INT (at offset 18)",
				"insert into t (k) select cast(r as int) + 20 from s where k = 1"},
			{"insert into t (k) select x from s", "result column 1 of the SELECT, of texts, for the column t.k of type INT (at offset 18)",
				"insert into t (k) select cast(x as int) + 25 from s where k = 1"},
			{"insert into e select a from s", "result column 1 of the SELECT, of integers, for the column e.b of type BLOB (at offset 14)",
				"insert into e select cast(a as blob) from s where k = 1"},
			{"insert into t (k, x) select k, b from s", "result column 2 of the SELECT, of blobs, for the column t.x of type TEXT (at offset 21)",
				"insert into t (k, x) select k + 27, cast(b as text) from s where k = 1"},
			{"insert into t (k, x) select k, coalesce(x, k) from s", "result column 2 of the SELECT, of several types, for the column t.x of type TEXT (at offset 21)",
				"insert into t (k, x) select k + 30, cast(coalesce(x, k) as text) from s"},
			{"insert into g select count(*), 1 from s", "result column 1 of the SELECT, of integers, for the column g.x of type TEXT (at offset 14)",
				"insert into g select cast(count(*) as text), 1 from s"},
			{"insert into g select row_number() over (order by k), 1 from s", "result column 1 of the SELECT, of integers, for the column g.x of type TEXT (at offset 14)",
				"insert into g select cast(x as text) || 'r', y from (select row_number() over (order by k) as x, 1 as y from s)"},
			{"insert into g select (select max(k) from s), 1", "result column 1 of the SELECT, of integers, for the column g.x of type TEXT (at offset 14)",
				"insert into g select cast(x as text) || 's', y from (select (select max(k) from s) as x, 1 as y)"},
			{"insert into g select x, 1 from s union all select k, 1 from s", "result column 1 of the SELECT, of integers and texts, for the column g.x of type TEXT (at offset 14)",
				"insert into g select cast(x as text) || 'v', k from s where k < 3 union all select cast(k as text) || 'u', 1 from s"},
			{"with y as (select k from s) insert into g select k, 1 from y", "result column 1 of the SELECT, of integers, for the column g.x of type TEXT (at offset 42)",
				"with y as (select k from s) insert into g select cast(k as text) || 'y', 1 from y"},
		} {
			got := d.i.execValues(c.src, nil)
			is.Equal(t, "not supported", got.err, c.src)
			is.Equal(t, "s4ql: not supported: "+c.err, got.message, c.src)
			d.same()
			d.run(c.cast).ok()
			d.same()
		}
		// NULL alone has no type, and the refusal comes also where the select gives no row.
		d.run("insert into c (k, x) select k, null from s").ok()
		d.run("insert into c (k, x) select k, a from s where 1 = 2").is("not supported")
		d.run("insert into c (k, x) select k + ?, ? from s", int64(50), int64(1)).is("not supported")
		d.run("insert into c (k, x) select k + ?, ? from s", int64(50), "x").ok()
		d.same()
	})

	t.Run("should refuse what the select refuses before the error of a default and of a part of RETURNING", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("create table f (k int primary key, n int default (abs(-9223372036854775807 - 1))) strict, without rowid").ok()
		for _, src := range []string{
			"insert into f (k) select s.k from s join t on t.a = s.a",
			"insert into f (k) select s.k from s join t on t.a = s.a on conflict (k) do update set n = 1",
			"insert into t (k) select s.k from s join t on t.a = s.a order by s.k, t.k returning 9223372036854775807 + 1",
			"insert into t (k) select s.k from s join t on t.a = s.a on conflict (k) do update set a = 9223372036854775807 + 1",
			"insert into t (k) select s.k from s join t on t.a = s.a on conflict (k) do update set a = 1 where 9223372036854775807 + 1 > 0",
			"insert into t (k) select k from s union all select s.k from s join t on t.a = s.a order by 1 returning 9223372036854775807 + 1",
		} {
			got := d.i.execValues(src, nil)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: join without a lookup on t"), src+": "+got.message)
		}
		d.same()
	})

	t.Run("should refuse WHERE TRUE where the table has a column of that name, and run WHERE 1 = 1", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run(`create table w (k int primary key, "true" int) strict, without rowid`).ok()
		d.run("insert into w values (1, 0), (2, 1)").ok()
		for _, from := range []string{"w", "s join w on w.k = s.k"} {
			got := d.i.execValues("insert into t (k) select 1 from "+from+" where true on conflict do nothing", nil)
			is.Equal(t, "s4ql: not supported: WHERE TRUE on a table with a column named true (at offset 18)", got.message)
			d.run("insert into t (k) select 1 from " + from + " where 1 = 1 on conflict do nothing").ok()
		}
		d.same()
	})

	t.Run("should refuse WHERE TRUE beside a result column named true, which SQLite tests there, and run WHERE 1 = 1", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("create table w (k int primary key, n int) strict, without rowid").ok()
		d.run("insert into w values (1, 1), (2, 0), (3, 3)").ok()
		for n, sel := range []string{
			"select k + %v, k as true from w where %v",
			`select k + %v, n as "TRUE" from w where %v order by k on conflict do nothing`,
			"select k + %v, 0 as true from w where %v",
			"select distinct k + %v, n as true from w where %v order by 1",
			"select k + 50, n from w union all select k + %v, n as true from w where %v",
			"select k + %v, count(*) as true from w where %v group by k",
			"select k + %v, row_number() over (order by k) as true from w where %v",
		} {
			src := "insert into t (k, a) " + sel
			if n == 4 {
				d.run("delete from t").ok()
			}
			got := d.i.execValues(fmt.Sprintf(src, n*100, "true"), nil)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: WHERE TRUE beside a result column named true (at offset "), src+": "+got.message)
			d.run(fmt.Sprintf(src, n*100, "1 = 1")).ok()
			d.same()
		}
		// SQLite reads TRUE as 1 where only the arm beside has the name.
		d.run("insert into t (k, a) select k + 700, n as true from w where 1 = 1 union all select k + 800, n from w where true").ok()
		d.same()
	})

	t.Run("should give the error of the select before that of a row, and write nothing", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("insert into t (k) values (1)").ok()
		// SQLite computes the whole select first where it reads t, and where the statement has a RETURNING.
		for _, src := range []string{
			"insert into t (k) select abs(k - 5 - 9223372036854775803) from t union all select abs(-9223372036854775807 - k) from t",
		} {
			d.run(src).is("1/1: integer overflow")
			d.same()
		}
	})

	t.Run("should fail with the error of a default that is a call of constants before the select, also where it gives no row", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table s (k int primary key) strict, without rowid",
			"create table t (k int primary key, n int default (abs(-9223372036854775807 - 1))) strict, without rowid")
		for _, src := range []string{"insert into t (k) select k from s", "insert into t (k) select k + 9223372036854775807 from s where 1 = 2", "insert into t (k) select 1"} {
			d.run(src).is("1/1: integer overflow")
		}
		d.run("insert into t (k, n) select 1, 2").ok()
		d.same()
	})

	t.Run("should give string or blob too big for a row whose record is longer than the length limit, and write nothing", func(t *testing.T) {
		d := newDuo(t, 1000,
			"create table s (k int primary key, x text) strict, without rowid",
			"create table t (k int primary key, x text, y text) strict, without rowid")
		d.run("insert into s values (1, 'a'), (2, ?)", strings.Repeat("x", 600)).ok()
		for _, src := range []string{
			"insert into t select k, x, x from s order by k",
			"insert into t (k, x) select k, x || x from s order by k",
			"insert into t select k, x, x from s order by k on conflict (k) do nothing",
		} {
			d.run(src).is("18/18: string or blob too big")
			d.same()
		}
		d.run("insert into t (k, y, x) select k, x, 'b' from s").ok()
		d.same()
	})

	t.Run("should hold the rows of the select in the budget of the statement, fail with ErrSpoolLimit above it, and write nothing then", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		i.spoolLimit = 4096
		i.restart(false, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{"create table s (k int primary key, x text) strict, without rowid", "create table t (k int primary key, x text) strict, without rowid"} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for k := range 64 {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into s values (%v, '%v')", k, strings.Repeat("x", 200))).err)
		}
		for _, buffer := range []int64{0, 1 << 20} {
			i.e.SetReturningMemory(buffer)
			for _, src := range []string{"insert into t select * from s", "insert into s select k + 100, x from s order by k on conflict (k) do nothing"} {
				_, err := i.c.Exec(t.Context(), src)
				is.Error(t, core.ErrSpoolLimit, err, src)
				is.EqualSlice(t, []string{"0"}, i.query("select count(*) from t").rows)
				is.EqualSlice(t, []string{"64"}, i.query("select count(*) from s").rows)
			}
			// The event counts the rows that fit, so an insert of that many succeeds, and one of a row more fails.
			_, err := i.c.Exec(t.Context(), "insert into t select * from s")
			is.Error(t, core.ErrSpoolLimit, err)
			e, _ := h.last(t)
			fit := e["statement.insert.rows"]
			_, err = i.c.Exec(t.Context(), "insert into t select * from s where k <= "+fit)
			is.Error(t, core.ErrSpoolLimit, err)
			is.Equal(t, "", i.exec("insert into t select * from s where k < "+fit).err, fit)
			is.Equal(t, fit, fmt.Sprint(i.changes))
			is.Equal(t, "", i.exec("delete from t").err)
			is.Equal(t, "", i.exec("insert into t select * from s where k < 8").err)
			is.Equal(t, int64(8), i.changes)
			is.Equal(t, "", i.exec("delete from t").err)
		}
	})

	t.Run("should read what its transaction wrote, take back its own rows alone where it fails, and be refused in a read-only transaction as in SQLite", func(t *testing.T) {
		d := selectDuo(t, 0)
		for _, commit := range []bool{false, true} {
			d.begin()
			d.run("insert into s (k, a) values (9, 90)").ok()
			d.run("insert into t (k, u) select k, a from s where k = 9").ok()
			is.True(t, d.run("insert into t (k, u) select k + 1, a from s where a is not null order by k desc").got.err != "")
			d.run("insert into t (k) select k from s where k < 3").ok()
			d.end(commit)
			d.same()
		}
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		for _, src := range []string{"insert into t (k) select k + 50 from s", "insert into t (k) select k from s where 1 = 2", "insert into t (k) select abs(-9223372036854775807 - k) from s where k = 1"} {
			is.Equal(t, "8/8: attempt to write a readonly database", d.i.execValues(src, nil).err, src)
		}
		is.NotError(t, d.i.c.Rollback(t.Context()))
	})

	t.Run("should give no rows of RETURNING through Exec, and insert the same", func(t *testing.T) {
		d := selectDuo(t, 0)
		d.run("insert into t (k) select k from s where k < 3 order by k returning k").ok()
		d.run("insert into t (k) select k from s where k > 2 order by k returning k").ok()
		d.same()
	})

	t.Run("should log the rows and no part of the select, and give the same table from the log alone", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table s (k int primary key, n int) strict, without rowid",
			"create table t (id int primary key, n int default (3 + 4), z text default 'z') strict, without rowid",
			"insert into s values (1, 1), (2, null), (3, 3)", "insert into t values (2, 0, 'old')")
		const src = "insert into t (id, z) select k, 'n' || cast(k as text) from s order by k on conflict (id) do update set n = n + excluded.id"
		d.run(src).ok()
		commits := readLog(d.i.store)
		last := commits[len(commits)-1]
		is.EqualSlice(t, []string{src}, logAnnotations(t, d.i.store)[len(commits)-1])
		is.Equal(t, 1, len(last.changes))
		var rows []string
		for _, row := range last.changes[0].GetUpsertRows().GetRows() {
			var values []string
			for _, v := range row.GetValues() {
				values = append(values, valueText(t, v))
			}
			rows = append(rows, strings.Join(values, ","))
		}
		slices.Sort(rows)
		is.EqualSlice(t, []string{`1,7,"n1"`, `2,2,"old"`, `3,7,"n3"`}, rows)
		want := d.same()
		for _, empty := range []bool{false, true} {
			d.i.restart(empty, engine.Options{})
			is.Equal(t, want, d.i.state())
		}
	})

	t.Run("should log the number of the rows of the select, and the first table that it names", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{
			"create table s (k int primary key, n int) strict, without rowid", "create table t (k int primary key, n int) strict, without rowid",
			"insert into s values (1, 1), (2, 2), (3, null)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, rows, changed, from, failed string }{
			{"insert into t select * from s", "3", "3", "s", ""},
			{"insert into t select * from s where true on conflict do nothing", "3", "0", "s", ""},
			{"insert into t select k + 2, n from s order by k", "3", "0", "s", "1"},
			{"insert into t select k + 10, n from (select k, n from s order by k limit 2)", "2", "2", "s", ""},
			{"insert into t select 20, 1", "1", "1", "", ""},
			{"insert into t select k, n from t where k = 1000", "0", "0", "t", ""},
			{"insert into t select s.k + 30, s.n from s join t on t.k = s.k", "3", "3", "s", ""},
		} {
			_, _ = i.c.Exec(t.Context(), c.src)
			e, _ := h.last(t)
			is.Equal(t, "insert", e["statement.kind"], c.src)
			is.Equal(t, "t", e["statement.table"], c.src)
			is.Equal(t, c.rows, e["statement.insert.rows"], c.src)
			is.Equal(t, c.changed, e["statement.rows"], c.src)
			is.Equal(t, c.from, e["statement.insert.select"], c.src)
			is.Equal(t, c.failed, e["statement.insert.failed_row"], c.src)
		}
	})

	t.Run("should log the unique index that the order under the LIMIT of the select needs, in a transaction and outside one", func(t *testing.T) {
		d, _ := joinedEvents(t)
		h := &events{}
		d.i.close()
		d.i.open(false, engine.Options{Logger: slog.New(h)})
		d.run("create table o (k int primary key, u int not null) strict, without rowid").ok()
		d.run("create unique index o_u on o (u)").ok()
		for _, tx := range []bool{false, true} {
			if tx {
				is.NotError(t, d.i.c.Begin(t.Context()))
			}
			got := d.i.exec("insert into g (k) select k from o order by u limit 1")
			is.Equal(t, "", got.err, got.message)
			event, _ := h.last(t)
			is.Equal(t, "o_u", event["statement.order.unique"])
		}
		is.NotError(t, d.i.c.Rollback(t.Context()))
	})

	t.Run("should log the unique indexes that the order of the select needs, and be refused without each of them alone", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range []string{
			"create table o (k int primary key, u int not null, w int not null, n int) strict, without rowid",
			"create table d (k int primary key, v int) strict, without rowid",
			"create unique index o_u on o (u)",
			"create unique index o_w on o (w)",
		} {
			is.Equal(t, "", i.exec(src).err, src)
		}
		tests := []struct{ src, unique string }{
			{"insert into d select n, k from o where n is not null order by u on conflict (k) do nothing", "o_u"},
			{"insert into d select k, n from o order by u returning k", "o_u"},
			{"insert into d select k, n from o order by u on conflict (k) do nothing returning k", "o_u"},
			// No two rows meet, or those that do are the same.
			{"insert into d select k, n from o order by u on conflict (k) do nothing", ""},
			{"insert into d select n, 7 from o where n is not null order by u on conflict (k) do update set v = excluded.v", ""},
			// The one index tells the rows that meet apart, and the other all rows.
			{"insert into d select w, n from o order by u on conflict (k) do nothing", ""},
		}
		for _, test := range tests {
			got := i.exec(test.src)
			is.Equal(t, "", got.err, test.src+": "+got.message)
			event, _ := h.last(t)
			is.Equal(t, test.unique, event[engine.AttrOrderUnique], test.src)
		}
		for name, column := range map[string]string{"o_u": "u", "o_w": "w"} {
			is.Equal(t, "", i.exec("drop index "+name).err)
			for _, test := range tests {
				is.Equal(t, map[bool]string{true: "not supported"}[test.unique == name], i.exec(test.src).err, name+": "+test.src)
			}
			is.Equal(t, "", i.exec("create unique index "+name+" on o ("+column+")").err)
		}
	})

	t.Run("should compute a default anew for each row, and a literal one", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table s (k int primary key) strict, without rowid",
			"create table t (id blob primary key default (randomblob(16)), k int, z real default 1.5, n text) strict, without rowid",
			"insert into s values (1), (2), (3)")
		d.i.random.count()
		got := d.i.execValues("insert into t (k) select k from s", nil)
		is.Equal(t, "", got.err)
		is.Equal(t, int64(3), d.i.changes)
		is.Equal(t, fmt.Sprint([]string{"3,3,real 1.5,null"}), fmt.Sprint(d.i.queryValues("select count(distinct id), count(distinct k), min(z), min(n) from t", nil).rows))
	})
}

// insertsSelect reports whether s is an insert of the rows of a select.
func insertsSelect(s stmt.Statement) bool {
	insert, ok := s.(*stmt.Insert)
	return ok && insert.Select != nil
}

// selectedPlan is the plan of [stmttest.PlanSelected] of the insert s of the text src, with the arguments args, on the database
// of o, under the length limit of limit bytes, or none, for an engine that is forced to an access, or nil.
func selectedPlan(t testing.TB, o *oracle, src string, s *stmt.Insert, args []any, limit int, forced *stmttest.Access) (*stmttest.SelectedPlan, error) {
	t.Helper()
	before, _ := o.changes(t)
	defer o.setChanges(t, before)
	name, _ := o.columns(t, s.Table.Value)
	innermost := s.Select
	for innermost.Body != nil {
		innermost = innermost.Body.Select
	}
	// An index is forced on each arm of a compound that has it.
	if forced != nil && forced.Index != "" && !stmttest.Compounds(s.Select) && (!innermost.HasTable() || !slices.ContainsFunc(o.joinTable(t, innermost.Table).Indexes, func(ix stmttest.TableIndex) bool { return ix.Name == forced.Index })) {
		forced = nil
	}
	table := func(n stmt.Name) stmttest.JoinTable {
		if _, columns := o.columns(t, n.Value); columns == nil {
			return stmttest.JoinTable{}
		}
		return o.joinTable(t, n)
	}
	query := func(src string, args []any) ([]string, error) {
		if a := o.unlimited(t, src, args...); a.err != "" {
			return nil, errors.New(a.err)
		} else {
			return a.rows, nil
		}
	}
	run := func(src string, args []any) ([]string, int64, string) {
		a := o.run(t, src, args...)
		changes, _ := o.changes(t)
		return a.rows, changes, a.err
	}
	return stmttest.PlanSelected(src, s, args, table, name, limit, forced, o.joinRows(t), query, run)
}

// meetRefusal is [stmttest.MeetRefusal] of the insert s with the arguments args on the database of o.
func meetRefusal(t testing.TB, o *oracle, s *stmt.Insert, args []any) (refusal string, sure bool) {
	t.Helper()
	return stmttest.MeetRefusal(s, args, func(n stmt.Name) stmttest.JoinTable {
		if _, columns := o.columns(t, n.Value); columns == nil {
			return stmttest.JoinTable{}
		}
		return o.joinTable(t, n)
	}, o.joinRows(t))
}

// openRefusal is [stmttest.OpenRefusal] of the select of the insert s with a RETURNING, as the message of s4ql, with the arguments args on the
// database of o, or "". sure is false for one that no model holds, and where the engine can refuse what the model tells apart.
func openRefusal(t testing.TB, o *oracle, s *stmt.Insert, args []any) (refusal string, sure bool) {
	t.Helper()
	if !s.Returning.Present() {
		return "", true
	}
	refusal, err := stmttest.OpenRefusal(s.Select, func(n stmt.Name) stmttest.JoinTable { return o.joinTable(t, n) }, args)
	switch {
	case err != nil:
		return "", false
	case refusal == "":
		return "", !stmttest.ReadsNested(s.Select)
	}
	return "s4ql: not supported: " + refusal, true
}

// setRows makes the rows of the table of the name those given, in the order of its columns, on run, which runs a statement.
func setRows(t testing.TB, name string, rows []string, run func(src string, args []any) string) {
	t.Helper()
	is.Equal(t, "", run("delete from "+stmttest.Quote(name), nil))
	for _, row := range rows {
		values, err := stmttest.RowValues(row)
		is.NotError(t, err)
		places := strings.TrimSuffix(strings.Repeat("?, ", len(values)), ", ")
		is.Equal(t, "", run("insert into "+stmttest.Quote(name)+" values ("+places+")", values))
	}
}

// setRows is [setRows] on the instance, whose count of changes stays.
func (i *instance) setRows(name string, rows []string) {
	i.t.Helper()
	before := i.changes
	setRows(i.t, name, rows, func(src string, args []any) string { return i.execValues(src, values(args)).err })
	i.changes = before
}

// checkInsertSelect runs the call c of the insert s of the rows of a select on both instances of the pair, of which the other
// one's select reads every row of its table, and compares each with [stmttest.SelectedPlan],
// and its table with that of the plan. SQLite's run of the text must give the same, unless s4ql's rules differ: an evaluation error, and the error of the select before that of a
// row. The other instance and SQLite then get the rows of the instance. An insert that SQLite does not prepare, that a read-only
// transaction refuses, or whose select no model holds is compared with SQLite alone.
func (p *pair) checkInsertSelect(c stmttest.Call, s *stmt.Insert) string {
	t, o := p.t, p.o
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	count := func(what string) {
		p.count(map[bool]string{true: "insertselect: ", false: "insertselect: outside its profile: "}[p.inserting] + what)
	}
	args := oracleArgs(c.Args)
	unheld := ""
	prepared := o.prepare(t, c.Src)
	switch {
	case prepared != nil:
		unheld = "names: " + messageKind(sqliteText(t, prepared))
	case p.readOnly:
		unheld = "a read-only transaction"
	case len(args) != s.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }):
		unheld = "arguments"
	}
	name, columns := o.columns(t, s.Table.Value)
	table := stmttest.TableRows(name, columns)
	var answers []answer
	var tables [][]string
	var decided *stmttest.SelectedOutcome
	for n, i := range []*instance{p.i, p.other} {
		var forced *stmttest.Access
		if n == 1 {
			i.e.SetPath(engine.Path{Full: true})
		}
		if i.e.ScansAll() {
			forced = &stmttest.Access{Full: true}
		}
		if i.events != nil {
			i.events.keep(true)
		}
		before := i.changes
		run := i.execValues
		if c.Query {
			run = i.queryValues
		}
		got := run(c.Src, values(c.Args))
		var event map[string]string
		if i.events != nil {
			if event = i.events.keep(false); event == nil {
				return fail("the insert logs no event")
			}
		}
		if n == 0 {
			p.last = got
			p.y.add(c.Src, got)
			// An error of the names, and that of a write in a read-only transaction, come before a refusal.
			judged := prepared == nil && !p.readOnly || got.err == "not supported"
			if failure := judgeForm(c, got, func(what string) { p.count(c.RefusalKind(p.refusalKindOf(c), what)) }); judged && failure != "" {
				return fail("%v", failure)
			}
			if c.Follows != "" && got.err == "" {
				count("follows a refusal: " + c.Follows)
			}
		}
		answers = append(answers, got)
		if excuse, failure := checkArguments(c, got); excuse != "" {
			if failure == "" && n == 1 {
				p.y.excused(excuse)
			}
			if failure != "" || n == 1 {
				return failure
			}
			continue
		}
		if unheld != "" && unheld != "not held by a model" {
			continue
		}
		rows := i.queryValues(table, nil)
		if rows.err != "" {
			return fail("the instance gives %v for its table", rows)
		}
		tables = append(tables, append([]string{}, rows.rows...))
		if got.err != "" && i.changes != before && (i.changes != 0 || got.err == "not supported" || got.err == evaluationError) {
			return fail("the engine %v counts %v changes after %v, and %v before", n, i.changes, got.err, before)
		}
		if got.err == "not supported" && (c.Refusal != "" || !p.inserting) {
			if len(got.before) > 0 {
				return fail("the engine refuses the insert after the rows %v", got.before)
			}
			if stmttest.Meets(got.message) {
				if refusal, _ := meetRefusal(t, o, s, args); refusal == "" || !strings.HasPrefix(got.message, refusal) {
					return fail("the engine refuses the insert with %q, and the rules with %q", got.message, refusal)
				}
			}
			if refusal, sure := openRefusal(t, o, s, args); opens(got) && sure && got.message != refusal {
				return fail("the engine refuses the insert with %q, and the rules with %q", got.message, refusal)
			}
			if strings.Contains(got.message, "ON UPDATE CASCADE") && !slices.Contains(stmttest.CascadeRefusals(s, keyed{t, o}), got.message) {
				return fail("the engine refuses the insert with %q, and no cascade of it changes what it reads", got.message)
			}
			continue
		}
		plan, err := selectedPlan(t, o, c.Src, s, args, p.i.limit, forced)
		if errors.Is(err, stmttest.ErrSelectNotHeld) || errors.Is(err, stmttest.ErrNotHeld) {
			unheld = "not held by a model"
			if p.inserting && !strings.Contains(c.Src, "cast(") {
				// The models of selects have no CAST AS TEXT.
				return fail("the model of the insert does not hold it: %v", err)
			}
			continue
		}
		if err != nil {
			return fail("the model of the insert: %v", err)
		}
		var changes *int64
		if got.err == "" {
			changes = new(i.changes)
		}
		outcome, failure := plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: valuesAnswer(got, c.Query, changes, event), Table: tables[n]})
		if failure != "" {
			return fail("the engine %v: %v", n, failure)
		}
		if n == 0 {
			decided = outcome
			plan.Kinds(outcome, func(n stmt.Name) string { table, _ := o.columns(t, n.Value); return table }, count)
		}
	}
	got := answers[0]
	if got.err == "" && unheld != "" && prepared == nil {
		if refusal, sure := meetRefusal(t, o, s, args); sure && refusal != "" {
			return fail("the engine gives %v, and the rules refuse the insert with %q", got, refusal)
		}
		if refusal, _ := openRefusal(t, o, s, args); refusal != "" {
			return fail("the engine gives %v, and the rules refuse the insert with %q", got, refusal)
		}
	}
	is.Equal(t, "", o.run(t, "savepoint s4ql_selected").err)
	want := o.run(t, c.Src, args...)
	if len(args) != s.Parameters() {
		want = got
	}
	changes, _ := o.changes(t)
	if !c.Query {
		want.columns, want.rows = "", nil
	}
	end := func(back bool) {
		if back {
			is.Equal(t, "", o.run(t, "rollback to s4ql_selected").err)
		}
		is.Equal(t, "", o.run(t, "release s4ql_selected").err)
	}
	if tables == nil {
		// Nothing was written.
		end(true)
		for n, got := range answers {
			if got.err == "not supported" && prepared == nil && !p.readOnly {
				continue
			}
			if got.err != want.err || prepared != nil && got.offset != want.offset {
				return fail("the engine %v gives %v (%v at %v), and SQLite %v (at %v)", n, got, got.message, got.offset, want, want.offset)
			}
		}
		o.setChanges(t, p.i.changes)
		p.prev = p.i.changes
		count(unheld)
		p.y.compared()
		return ""
	}
	same := func() bool {
		return got.String() == want.String() && (got.err != "" || changes == p.i.changes && slices.Equal(tables[0], o.unlimited(t, table).rows))
	}
	switch {
	case c.Query && returnedAs(got, want) != "":
		end(true)
		return fail("%v", returnedAs(got, want))
	case same():
		count("as SQLite does the text")
		end(got.err != "")
	case got.err == "not supported", got.err == evaluationError, got.err == tooBig, want.err == tooBig, got.eval != nil,
		got.err == "1/1: integer overflow" && (decided == nil || decided.Err != "" || strings.HasPrefix(want.err, "19/")):
		// A rule of s4ql's own, or the error of the select, which SQLite can give after that of a row.
		end(true)
		if strings.HasPrefix(want.err, "19/") {
			count("the error of the select, where SQLite gives that of a row before it")
		}
		if got.err == "" {
			o.setRows(t, name, tables[0])
		}
	default:
		// SQLite can read the tables another way than s4ql does. Where nothing states the order of the rows, it shows in which constraint
		// of which row fails first, and in nothing else.
		promised := s.Select.OrderBy != nil || got.err == "" || want.err == "" || decided != nil && len(decided.Rows) < 2
		zeros := promised && got.err == "" && want.err == "" && sameButZeros(nil, true, got.rows, want.rows) && sameButZeros(nil, true, tables[0], o.unlimited(t, table).rows)
		end(true)
		if zeros && insertsOnPath(t, o, c.Src, args, s, table, got, p.i.changes, tables[0]) {
			count(otherZeroKind)
			o.setRows(t, name, tables[0])
			break
		}
		if promised {
			return fail("the engine gives %v and the rows %v in the table, and SQLite, for one order of the rows, %v and %v changes", got, tables[0], want, changes)
		}
		count("another constraint fails first in the order of SQLite")
		if got.err == "" {
			o.setRows(t, name, tables[0])
		}
	}
	if got.err != answers[1].err && decided == nil && unheld == "" {
		return fail("the engine gives %v, and the other instance %v", got, answers[1])
	}
	if !slices.Equal(tables[0], tables[1]) {
		if unheld != "" && s.Conflict.Present() && len(tables[0]) == len(tables[1]) && !sameButZeros(nil, true, tables[0], tables[1]) {
			return fail("the engine leaves the rows %v in the table, and the other instance %v", tables[0], tables[1])
		}
		p.other.setRows(name, tables[0])
		p.repaired = true
	}
	p.other.changes = p.i.changes
	o.setChanges(t, p.i.changes)
	p.prev = p.i.changes
	if p.inTx {
		count("insert in a write transaction: " + map[bool]string{true: "ok", false: "fails"}[got.err == ""])
	}
	if unheld != "" {
		count(unheld)
	}
	p.y.compared()
	return ""
}

// insertsOnPath reports whether SQLite, on one of the paths of [pathAnswers] of the select of the insert s of the text src, gives the
// rows of the answer got and as many changes as given, and leaves the rows that the query table gives as stored. The database stays as it was.
func insertsOnPath(t testing.TB, o *oracle, src string, args []any, s *stmt.Insert, table string, got answer, given int64, stored []string) bool {
	t.Helper()
	is.Equal(t, "", o.run(t, "savepoint s4ql_path").err)
	defer func() { is.Equal(t, "", o.run(t, "release s4ql_path").err) }()
	for _, want := range pathAnswers(t, o, src, args, s.Select) {
		changes, _ := o.changes(t)
		same := want.err == "" && got.columns == want.columns && given == changes && slices.Equal(got.rows, want.rows) && slices.Equal(stored, o.unlimited(t, table).rows)
		is.Equal(t, "", o.run(t, "rollback to s4ql_path").err)
		if same {
			return true
		}
	}
	return false
}

// setRows is [setRows] on SQLite, without the length limit.
func (o *oracle) setRows(t testing.TB, name string, rows []string) {
	t.Helper()
	setRows(t, name, rows, func(src string, args []any) string { return o.unlimited(t, src, args...).err })
}

// flatInsert is an insert of the rows of a select as VALUES with its arguments, or without a text one that writes nothing.
type flatInsert struct {
	src  string
	args []any
}

// insertSelect is [run.filterWrite] for the insert s of the rows of a select, as [pair.checkInsertSelect] judges one. SQLite
// then runs the insert of the rows that the select gave. Where the event of the attempt is not known, the commit that holds the
// insert tells which order of the rows it had.
func (r *run) insertSelect(o *oracle, a *attempt, s *stmt.Insert, src string, args []any, readOnly bool, where string) string {
	r.t.Helper()
	known := a != nil && (a.state == succeeded || a.state == sqliteFailed || a.typeRefused || a.answer.err == evaluationError)
	count := func(kind string) {
		if r.q.Profile() == stmttest.InsertSelect {
			r.event("insertselect: " + kind)
		}
	}
	of := a
	if of == nil {
		of, _ = r.noteOf(src)
	}
	if of == nil {
		return "it is of no attempt"
	}
	if flat, ok := r.chosen[of.id]; ok && a == nil {
		if flat.src != "" {
			if got := o.run(r.t, flat.src, flat.args...); got.err != "" {
				return fmt.Sprintf("SQLite gives %v for the insert of its rows, %q", got, flat.src)
			}
		}
		return ""
	}
	if err := o.prepare(r.t, src); err != nil || readOnly {
		if want := o.run(r.t, src, args...); !known || a.answer.err != want.err {
			return fmt.Sprintf("the engine does not give the error of SQLite, %v", want)
		}
		count(map[bool]string{true: "names", false: "a read-only transaction"}[err != nil])
		return ""
	}
	r.mu.Lock()
	got, event := of.answer, of.logged
	r.mu.Unlock()
	if known && got.err == "not supported" {
		if len(got.before) > 0 {
			return fmt.Sprintf("the engine refuses it after the rows %v", got.before)
		}
		if of.call.Refusal != "" {
			return judgeForm(of.call, got, count)
		}
	}
	plan, err := selectedPlan(r.t, o, src, s, args, 0, r.forced(of))
	if errors.Is(err, stmttest.ErrSelectNotHeld) || errors.Is(err, stmttest.ErrNotHeld) {
		count("not held by a model")
		want := o.run(r.t, src, args...)
		if known && got.err != want.err || !known && want.err != "" {
			return fmt.Sprintf("the engine does not give the answer of SQLite, %v", want)
		}
		if refusal, _ := openRefusal(r.t, o, s, args); refusal != "" && (!known || got.err == "") {
			return fmt.Sprintf("the rules refuse the insert with %q", refusal)
		}
		return ""
	}
	if err != nil {
		return fmt.Sprintf("the model of the insert: %v", err)
	}
	var outcome *stmttest.SelectedOutcome
	if known {
		var changes *int64
		if got.err == "" && !a.partial {
			changes = new(a.changes)
		}
		var failure string
		if outcome, failure = plan.Judge(stmttest.SelectedAnswer{ValuesAnswer: valuesAnswer(got, a.query && !a.partial, changes, event)}); failure != "" {
			return failure
		}
		if of.call.Follows != "" && got.err == "" {
			count("follows a refusal: " + of.call.Follows)
		}
	} else {
		var tables []string
		for i := range plan.Outcomes {
			o := &plan.Outcomes[i]
			if !o.Succeeds() {
				continue
			}
			if r.committing != nil && len(r.committing.notes) == 1 && !holdsCommit(s.Table.Value, o.Table, r.committing) {
				continue
			}
			if text := strings.Join(o.Table, "\n"); !slices.Contains(tables, text) {
				tables = append(tables, text)
			}
			if outcome == nil {
				outcome = o
			}
		}
		if outcome == nil {
			return fmt.Sprintf("the insert is in the log, and by the rules it fails or writes other rows: %+v", plan.Outcomes)
		}
		if len(tables) > 1 {
			count("an insert of the log of which more than one order of its rows can be")
		}
	}
	plan.Kinds(outcome, func(n stmt.Name) string { table, _ := o.columns(r.t, n.Value); return table }, count)
	count("insert " + where)
	if outcome == nil || !outcome.Succeeds() {
		return ""
	}
	flat := flatInsert{}
	if flat.src, flat.args = outcome.Flat(); flat.src != "" {
		if want := o.run(r.t, flat.src, flat.args...); want.err != "" {
			return fmt.Sprintf("the engine inserts, and SQLite gives %v for the insert of its rows, %q", want, flat.src)
		}
	}
	if r.committing != nil {
		if r.chosen == nil {
			r.chosen = map[uint64]flatInsert{}
		}
		r.chosen[of.id] = flat
	}
	return ""
}

// holdsCommit reports whether the rows of the table of the name hold each row of the table that the commit c upserts.
func holdsCommit(name string, rows []string, c *logCommit) bool {
	for _, ch := range c.changes {
		if !ch.HasUpsertRows() || fold(ch.GetUpsertRows().GetTable()) != fold(name) {
			continue
		}
		for _, row := range ch.GetUpsertRows().GetRows() {
			var texts []string
			for _, v := range row.GetValues() {
				text, _ := valueString(v)
				texts = append(texts, text)
			}
			if !slices.Contains(rows, strings.Join(texts, ",")) {
				return false
			}
		}
	}
	return true
}

// conflictDuo has the tables of the tests of the order of the rows of an insert with ON CONFLICT: the sources s, with an index
// that gives its rows in another order than its key, and j, and the targets d, u with a second unique column, and i whose key has
// a random default.
func conflictDuo(t *testing.T) *duo {
	t.Helper()
	return newDuo(t, 0,
		"create table s (k int primary key, g int not null, v int, z real not null, x text not null) strict, without rowid",
		"create index s_g on s (g, v desc)",
		"create unique index s_x on s (x)",
		"create table j (a int, b int, v int, primary key (a, b)) strict, without rowid",
		"create table d (k int primary key, v int, z real) strict, without rowid",
		"create table u (k int primary key, v int, w int unique) strict, without rowid",
		"create table i (id text primary key default (lower(hex(randomblob(16)))), v int, w int default 3) strict, without rowid",
		"create table o (id text primary key default (hex(hex(randomblob(8)) || nullif('x', 'x'))), v int) strict, without rowid",
		"create table l (id int primary key default (length(randomblob(1))), v int) strict, without rowid",
		"create table c (id text primary key default ('a' || 'b' || lower(hex(randomblob(16)))"+strings.Repeat(" || 'x'", 60)+"), v int) strict, without rowid",
		"insert into s values (1, 1, 5, 0.0, 'e'), (2, 1, 9, -0.0, 'd'), (3, 2, 7, 1.0, 'c'), (4, 2, null, 1.0, 'b'), (5, 1, 7, -0.0, 'a')",
		"insert into j values (1, 1, 10), (1, 2, 20), (2, 1, 30), (3, 1, 40)",
		"insert into d values (2, 0, 0.5)",
		"insert into u values (3, 0, 30)",
	)
}

func TestEngine_insertSelectOnConflict(t *testing.T) {
	const update = " on conflict (k) do update set v = excluded.v"

	t.Run("should write the rows in the order that the select states where that can decide which of them stays, as SQLite does", func(t *testing.T) {
		d := conflictDuo(t)
		d.i.e.SetPath(engine.Path{})
		for _, src := range []string{
			// No two rows of the select meet.
			"insert into d (k, v) select k, v from s where true" + update,
			"insert into d (k, v) select g, count(*) from s group by g" + update,
			"insert into d (k, v) select g, max(v) from s group by g order by max(v)" + update,
			"insert into d (k, v) select distinct g, 4 from s where true on conflict (k) do nothing",
			"insert into d (k, v) select distinct s.k, s.v from s left join j on j.a = s.g where true" + update,
			"insert into d (k, v) select distinct s.k, s.v from s join j on j.a = s.g order by s.v" + update,
			"insert into d (k, v) select max(k), 4 from s where true" + update,
			"insert into d (k, v) select 2, 4" + update,
			"insert into d (v, k) select v, k from (select k, v from s where g = 1) where true" + update,
			"insert into d (k, v) select k, n from (select g as k, count(*) as n from s group by g) where true" + update,
			"insert into d (k, v) select row_number() over (order by v, k), v from s where true" + update,
			"insert into u (k, v) select k, v from s where true on conflict do nothing",
			"insert into i (v) select g from s where true on conflict (id) do update set v = 0",
			"insert into c (v) select g from s where true on conflict (id) do update set v = 0",
			// The order decides.
			"insert into d (k, v) select g, v from s order by k" + update,
			"insert into d (k, v) select g, v from s order by k desc" + update,
			"insert into d (k, v) select g, v from s order by k on conflict (k) do nothing",
			"insert into d (k, v) select g, v from s order by x" + update,
			"insert into d (k, v) select g, v from s order by v desc, g" + update,
			"insert into d (k, v) select g, v from s order by k limit 3" + update,
			"insert into d (k, v) select s.k, j.v from s join j on j.a = s.g order by j.b desc, j.a" + update,
			"insert into u (k, w) select g, k from s order by k on conflict (k) do update set v = excluded.w",
			"insert into u (k, w) select g, k + 40 from s order by k on conflict (k) do update set w = excluded.w",
			"insert into d (k, v) select k, v from (select g as k, v, k as n from s) order by n desc" + update,
			"insert into d (k, v) select g, v from s where k = 1 union all select g, v from s where k = 2 order by 1, 2" + update,
			// The rows that tie are the same.
			"insert into d (k, v) select g, 7 from s order by g" + update,
			"insert into d (k, v) select g, 7 from s where true" + update,
			// So for a compound.
			"insert into d (k, v) select g, v from s where k > 2 union select g, v from s where k < 3 order by 1, 2" + update,
			"insert into d (k, v) select g, v from s union select 1, 8 order by v desc, g on conflict (k) do nothing",
			"insert into d (k, v) select 1, 20 union select g, v from s union all select 2, 8 order by 2, 1" + update,
			"insert into d (k, v) select 1, 20 union all select g, v from s union select 2, 8 order by 2 desc, 1 on conflict (k) do nothing",
			"insert into d (k, v) select 1, 8 union all select 1, 7 union all select 1, 9 order by 2, 1" + update,
			"insert into d (k, v) select g, v from s union select 1, 8 order by 2 desc" + update,
			"insert into d (k) select g from s union all select 1 on conflict (k) do nothing",
			// An equality of the select leaves its rows in one order, whichever columns meet.
			"insert into d (k, v) select v, k from s where g = 1 and k = v order by v" + update,
			"insert into u (k, w) select k, k + 40 from s order by k on conflict (k) do update set w = excluded.w",
		} {
			d.begin()
			got := d.run(src).got
			is.Equal(t, "", got.err, src+": "+got.message)
			is.Equal(t, d.o.run(t, "select k, v, z from d order by k").String(), d.i.query("select k, v, z from d order by k").String(), src)
			is.Equal(t, d.o.run(t, "select * from u order by k").String(), d.i.query("select * from u order by k").String(), src)
			d.end(false)
		}
	})

	t.Run("should refuse ON CONFLICT where the order of SQLite's plan decides which row stays, before it writes one", func(t *testing.T) {
		d := conflictDuo(t)
		const (
			none = "ON CONFLICT in an INSERT of a SELECT without ORDER BY whose rows can meet"
			tie  = "ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY"
		)
		for _, c := range []struct{ what, src string }{
			{none, "insert into d (k, v) select g, v from s where true" + update},
			{none, "insert into d (k, v) select g, v from s where true on conflict do nothing"},
			{none, "insert into d (k, v) select distinct g, v from s where true" + update},
			{none, "insert into d (k, v) select distinct s.k, j.v from s join j on j.a = s.g where true" + update},
			// A list that a pinned column or another listed one decides says nothing here.
			{none, "insert into d (k, v) select distinct g, g + 1 from s where true" + update},
			{none, "insert into d (k, v) select distinct g, v from s where v = 7" + update},
			{none, "insert into d (k, v) select g, max(v) from s group by g, x" + update},
			{none, "insert into d (k, v) select s.k, j.v from s join j on j.a = s.g where true" + update},
			{none, "insert into d (k, v) select k + 1, v from s where true" + update},
			{none, "insert into d (k, v) select g, v from s union all select 1, 2" + update},
			{none, "insert into d (k, v) select k, v from (select g as k, v from s) where true" + update},
			{none, "insert into d (k, z) select g, z from s where true on conflict (k) do nothing"},
			{none, "insert into d (k, z) select 1, z from s where true on conflict (k) do nothing"},
			// The default is random, and one for every row.
			{none, "insert into l (v) select distinct v from s where true on conflict (id) do nothing"},
			{none, "insert into o (v) select distinct v from s where true on conflict (id) do nothing"},
			// The equal rows of a UNION ALL get different numbers.
			{none, "insert into d (k, v) select k, row_number() over (order by k) from (select 1 as k union all select 1) where true on conflict (k) do nothing"},
			// Neither body shows what tells its rows apart.
			{none, "insert into d (k, v) select 1, x.v from (select v, row_number() over (partition by g order by v, k) as n from s) as x join (select max(a) as m from j) as y on y.m = x.n where true on conflict (k) do nothing"},
			// Rows with one key and other zeros, of which the plan of the arm gives the first.
			{none, "insert into d (k, z) select g, z from s union select 9, 9.0 union all select g, z from s where true on conflict (k) do nothing"},
			{none, "insert into u (k, v, w) select k, v, g from s where true on conflict (k) do nothing"},
			{none, "insert into u (k, w) select k, v from s where true on conflict (k) do update set w = excluded.w"},
			// The order in which a UNION merges its arms, and that of the arms of a UNION ALL, are the plan's too.
			{none, "insert into d (k, v) select g, v from s where k > 2 union select g, v from s where k < 3" + update},
			{none, "insert into d (k, v) select g, v from s union select 1, 8 on conflict (k) do nothing"},
			{none, "insert into d (k, v) select 1, 20 union select g, v from s union all select 2, 8" + update},
			{none, "insert into d (k, v) select 1, 8 union all select 1, 7" + update},
			{none, "insert into d (k, v) select k, v from s union all select k, v + 1 from s where k < 4 on conflict (k) do nothing"},
			{tie, "insert into d (k, v) select g, v from s union select 1, 8 order by 1" + update},
			{tie, "insert into d (k, v) select g, v from s order by g" + update},
			{tie, "insert into d (k, z) select g, z from s order by g, z on conflict (k) do nothing"},
			{tie, "insert into d (k, v) select s.g, j.v from s join j on j.a = s.g order by s.k" + update},
			{tie, "insert into d (k, z) select g, z from s union all select 1, 0.0 order by 1, 2 on conflict (k) do nothing"},
			{tie, "insert into d (k, v) select g, v from s union all select 1, 2 order by 1" + update},
			// A row that comes twice has two random values, and one that comes with either zero shows it through a CAST too.
			{none, "insert into d (k, v) select k, instr(hex(randomblob(4)), '0') from (select 1 as k union all select 1) where true on conflict (k) do nothing"},
			{tie, "insert into d (k, v) select k, instr(hex(randomblob(4)), '0') from (select 1 as k union all select 1) as u order by k on conflict (k) do nothing"},
			{tie, "insert into d (k, v) select u.k, j.v from (select 1 as k union all select 1) as u left join j on j.a = u.k and j.b = length(randomblob(1)) order by u.k on conflict (k) do nothing"},
			{tie, "insert into d (k, z) select u.g, cast(u.z as real) as x from (select g, z from s where k < 3 union all select g, z from s where k > 2) as u order by x on conflict (k) do nothing"},
		} {
			d.refused(c.what, "on conflict", c.src)
		}
		// Without ON CONFLICT, two rows that meet fail in every order.
		d.run("insert into d (k, v) select g, v from s").is("19/1555: UNIQUE constraint failed: d.k")
		d.same()
	})
}

func TestEngine_insertSelectCascaded(t *testing.T) {
	const what = "INSERT of a SELECT that reads a table whose rows ON UPDATE CASCADE of its DO UPDATE changes"
	tables := []string{
		"create table p (k int primary key, u int unique, w int) strict, without rowid",
		"create table s (k int primary key, ref int unique references p (u) on update cascade) strict, without rowid",
		"create table q (k int primary key, ref int references s (ref) on update cascade) strict, without rowid",
		"create table n (k int primary key, ref int references p (u)) strict, without rowid",
		"create table o (k int primary key, u int unique, up int references o (u) on update cascade) strict, without rowid",
		"insert into p values (1, 1, 0), (2, 2, 0)",
		"insert into s values (2, 1)",
		"insert into q values (3, 1)",
		"insert into n values (2, 2)",
		"insert into o values (1, 1, null), (2, 2, 1), (3, 3, 2)",
	}
	const update = " on conflict (k) do update set u = excluded.u"

	t.Run("should refuse a select that reads a table which the DO UPDATE changes by ON UPDATE CASCADE, and write nothing", func(t *testing.T) {
		d := newDuo(t, 0, tables...)
		// The offset is that of the name after the |.
		for _, marked := range []string{
			"insert into p (k, u) select 1, 11 union all select max(k), max(ref) + 20 from |s where true" + update,
			"insert into p (k, u) select max(k), max(ref) + 20 from |s where true" + update,
			"insert into p (k, u) select max(k), max(ref) + 20 from |s where true" + update + " returning k",
			"insert into p (k, u) select max(k), max(ref) + 20 from |S where true" + update,
			// The key of a key.
			"insert into p (k, u) select max(k), max(ref) + 20 from |q where true" + update,
			"insert into p (k, u) select max(n.k), max(s.ref) from n join |s on s.k = n.k where true" + update,
			"insert into p (k, u) select max(k), 20 from (select k from |s) where true" + update,
			"with x as (select k from |s) insert into p (k, u) select max(k), 20 from x where true" + update,
			"insert into p (k, u) select max(k), 20 from n where exists (select * from |s where s.k = n.k)" + update,
			"insert into p (k, u) select max(k), 20 from n where k in (select k from |s)" + update,
			"insert into p (k, u) select 1, (select max(ref) + 20 from |s)" + update,
			"insert into p (k, u) select max(n.k), 20 from n join p as o on o.k = n.k and n.k in (select k from |s) where true" + update,
			"insert into p (k, u) select k, 20 from n group by k having k in (select k from |s)" + update,
			// SQLite reads the rows of a select of the table itself first, and does not have to for the other one.
			"insert into p (k, u) select max(p.k), max(s.ref) + 20 from p join |s on s.k = p.k where true" + update,
		} {
			src := strings.Replace(marked, "|", "", 1)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", what, strings.Index(marked, "|")), d.run(src).got.message, src)
			d.same()
		}
	})

	t.Run("should run a select of a table that no cascade of the statement changes", func(t *testing.T) {
		for _, src := range []string{
			"insert into p (k, u) select max(k) + 5, max(ref) + 20 from s",
			"insert into p (k, u) select max(k), max(ref) + 20 from s where true on conflict do nothing",
			// It sets no column that a key references.
			"insert into p (k, w) select max(k), max(ref) + 20 from s where true on conflict (k) do update set w = excluded.w",
			"insert into p (k, u) select 1, max(ref) + 20 from n where true" + update,
			"with x as (select k from s) insert into p (k, u) select 1, 20" + update,
			// SQLite reads the rows of a select of the table itself first.
			"insert into o (k, u) select k, coalesce(up, 0) + 10 from o order by k" + update,
			"insert into p (k, u) select 1, max(u) + 20 from p where true" + update,
			"insert into s (k, ref) select 2, max(k) from p where true on conflict (k) do update set ref = excluded.ref",
		} {
			d := newDuo(t, 0, tables...)
			d.run(src).ok()
			d.same()
		}
	})
}

func TestEngine_insertSelectOfArms(t *testing.T) {
	tables := []string{
		"create table m (k int primary key, v int not null, z real not null) strict, without rowid",
		"create table d (k int primary key, v int, z real) strict, without rowid",
		"insert into m values (1, 1, -0.0), (2, 1, 0.0), (3, 1, -0.0)",
	}

	t.Run("should refuse rows of a UNION ALL that meet and differ in the sign of a zero alone", func(t *testing.T) {
		d := newDuo(t, 0, tables...)
		for _, src := range []string{
			"insert into d select k, v, z from (select 1 as k, v, z from m union all select 8, 1, 1.0) where true order by k, v, z on conflict do nothing",
			"insert into d select k, v, z from (select 1 as k, v, v * 0.0 as z from m union all select 8, 1, 1.0) where true order by k, v, z on conflict (k) do update set z = excluded.z",
			"with x as (select 1 as k, v, z from m union all select 8, 1, 1.0) insert into d select k, v, z from x where true order by k, v, z on conflict (k) do nothing",
		} {
			want := fmt.Sprintf("s4ql: not supported: ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY (at offset %v)", strings.Index(src, "on conflict"))
			is.Equal(t, want, d.run(src).got.message, src)
			d.same()
		}
	})

	t.Run("should insert those that are the same row, or whose order decides nothing", func(t *testing.T) {
		for _, src := range []string{
			"insert into d select k, v, z from (select 1 as k, v, z + 0.0 as z from m union all select 8, 1, 1.0) where true order by k, v, z on conflict do nothing",
			"insert into d select k, v, 0.5 from (select 1 as k, v, z from m union all select 8, 1, 1.0) where true order by k, v, z on conflict do nothing",
			"insert into d (k, v) select k, v from (select 1 as k, v from m union all select 8, 1) where true order by k, v on conflict do nothing",
		} {
			d := newDuo(t, 0, tables...)
			d.run(src).ok()
			d.same()
		}
	})
}
