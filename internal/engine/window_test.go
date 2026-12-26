package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// windowDuo of a table p with NULLs and ties in every column but its key, a table c that joins it, and
// a table m with a key of two columns, each of which ties.
func windowDuo(t *testing.T, limit int) *duo {
	t.Helper()
	return newDuo(t, limit,
		"create table p (k int primary key, g text, n int, r real, b blob) strict, without rowid",
		"create index pn on p (n desc)",
		"create index pg on p (g, n)",
		"create table c (k int primary key, p int, v text) strict, without rowid",
		"create index cp on c (p)",
		"create table e (k int primary key, g text) strict, without rowid",
		"create table m (b text, n int, a int, primary key (a, b)) strict, without rowid",
		"insert into m values ('x', 2, 1), ('y', 1, 1), ('x', 1, 2), ('z', null, 2), ('y', 2, 6), ('x', 2, 6)",
		"insert into p values (1, 'a', 3, 1.5, x'00')",
		"insert into p values (2, 'b', 3, 0.0, x'')",
		"insert into p values (3, null, 1, -0.0, null)",
		"insert into p values (4, 'a', null, null, x'00')",
		"insert into p values (5, null, null, 1.5, x'0000')",
		"insert into p values (6, 'A', 2, -2.0, null)",
		"insert into p values (7, 'a', 3, 0.5, x'01')",
		"insert into p values (8, 'b', 1, null, x'')",
		"insert into c values (1, 1, 'x')",
		"insert into c values (2, 1, 'y')",
		"insert into c values (3, 6, null)",
		"insert into c values (4, 4, 'x')",
		"insert into c values (5, null, 'x')",
		"insert into c values (6, 1, 'x')",
	)
}

func TestEngine_window(t *testing.T) {
	// ordered runs each statement in both directions, whose rows come in SQLite's order.
	ordered := func(t *testing.T, d *duo, srcs ...string) {
		t.Helper()
		for _, src := range srcs {
			var args []any
			for range strings.Count(src, "?") {
				args = append(args, int64(2))
			}
			for seed := range uint64(4) {
				d.i.e.SetSeed(seed)
				got := d.i.queryValues(src, values(args))
				want := d.o.runAsWritten(t, src, args...)
				is.Equal(t, "", want.err, src)
				is.Equal(t, want.String(), got.String(), src+" "+got.message)
				is.EqualSlice(t, want.rows, got.rows, src)
			}
		}
	}

	t.Run("should count the rows after WHERE and before LIMIT", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select k, count(*) over () as n from p order by k",
			"select k, count(*) over () as n from p order by k limit 3",
			"select k, count(*) over () as total from p where n > 1 order by n desc, k limit 2",
			"select k, count(*) over () as n from p where n = 3 order by k limit 1",
			"select k, count(*) over () from p where k = 4 order by k limit 5",
			"select k, count(*) over () from p where k = 99 order by k limit 5",
			"select k, count(*) over () from p order by k limit 0",
			"select *, count(*) over () from p where g is not null order by r, k limit ?",
			"select count(*) over (), k + 1 as x from p where g in ('a', 'b') order by x desc, k limit 3",
			"select count(*) over (), k, count(*) over () as n from p order by g desc, k desc limit 4",
			"select k, count(*) over () from e order by k",
			"select k, 'x' as a, ? as b, exists (select * from c) as c, count(*) over () from p order by k limit 2",
		)
	})

	t.Run("should count the pairs of a join", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select p.k, c.k, count(*) over () from p join c on c.p = p.k order by p.k, c.k limit 2",
			"select p.k, c.k, count(*) over () from p left join c on c.p = p.k order by p.k desc, c.k limit 3",
			"select p.k, c.k, count(*) over () from p left join c on c.p = p.k where c.k is null order by p.k, c.k limit 3",
			"select *, count(*) over () as total from p join c on c.p = p.k where v = 'x' order by p.k, c.k",
			"select p.k, d.k, count(*) over () from p join c on c.p = p.k left join c d on d.p = c.k order by p.k, c.k, d.k limit 4",
		)
	})

	t.Run("should count the groups after HAVING", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select g, count(*), count(*) over () from p group by g order by g",
			"select g, count(*), count(*) over () as total from p group by g having count(*) > 1 order by g desc limit 1",
			"select g, sum(k) as s, count(*) over () from p group by g order by s desc, g limit 2",
			"select g, max(n), count(*) over () from p where n is not null group by g order by max(n), g",
			"select lower(g) as l, count(*) over () from p group by lower(g) order by l",
			"select g, n, count(*) over () from p group by g, n order by n, g limit 3",
			"select k, count(*) over () from p group by k order by k limit 2",
			"select p.g, count(*) over (), count(*) from p join c on c.p = p.k group by p.g order by p.g",
			"select g, count(*) over () from p where k > 99 group by g order by g",
			"select g, avg(n), count(*) over () from p group by g having avg(n) > 1.0 order by g",
		)
	})

	t.Run("should number the rows in the order of the window, whatever the order of the statement", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select k, row_number() over (order by k) from p order by k",
			"select k, row_number() over (order by k desc) from p order by k",
			"select k, row_number() over (order by n, k) from p order by k",
			"select k, row_number() over (order by n desc, k) from p order by k",
			"select k, row_number() over (order by n desc, k desc) as rn from p order by rn",
			"select k, row_number() over (order by n, k) as rn from p order by rn limit 3",
			"select k, row_number() over (order by n, k) as rn from p order by rn desc limit 3",
			"select k, row_number() over (order by r, k) from p order by g, k limit 4",
			"select k, row_number() over (order by b desc, k) from p order by k",
			"select k, row_number() over (order by lower(g), k) from p order by k",
			"select k, row_number() over (order by n is null, n, k) from p order by k",
			"select k, row_number() over (order by n > ?, k) from p order by k",
			"select k, row_number() over (order by k, n) from p where n = 3 order by k desc",
			"select row_number() over (order by n, k) as rn, * from p order by rn",
			"select row_number() over (order by k) from e order by k",
			"select k, row_number() over (order by n, k) as rn, k + 1 as x from p order by x desc, rn",
		)
	})

	t.Run("should restart at each partition, also that of NULL", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select k, row_number() over (partition by g order by k) from p order by k",
			"select k, g, row_number() over (partition by g order by n desc, k) as rn from p order by g, rn",
			"select k, row_number() over (partition by g, n order by k desc) from p order by k",
			"select k, row_number() over (partition by lower(g) order by r desc, k) from p order by k",
			"select k, row_number() over (partition by n is null order by k) from p order by k limit 5",
			"select k, row_number() over (partition by n > ? order by k) from p order by k",
			"select k, row_number() over (partition by r * 0.0 order by k) from p order by k",
			"select k, row_number() over (partition by n order by k) as rn from p order by rn, k",
			"select k, row_number() over (partition by k order by n) from p order by k",
			"select k, row_number() over (partition by b order by k) from p order by k",
		)
	})

	t.Run("should number the pairs of a join, and those of the row of NULLs of a left join", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select p.k, c.k, row_number() over (partition by p.k order by c.k desc) from p join c on c.p = p.k order by p.k, c.k",
			"select p.k, c.k, row_number() over (partition by p.g order by c.k desc, p.k) as rn, count(*) over () from p left join c on c.p = p.k order by p.g, rn",
			"select p.k, c.k, row_number() over (order by v, p.k, c.k) as rn from p left join c on c.p = p.k where p.k > 1 order by rn limit 3",
		)
	})

	t.Run("should count and number the rows and groups of a LIKE, also in the terms of a window", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select k, count(*) over () as n, row_number() over (order by g like 'a', k) as x from p where g like '%' order by k limit 3",
			"select k, row_number() over (partition by g like 'a%' order by g not like 'b', k desc) as x from p where n > 0 or g not like 'b' order by k",
			"select g like 'a' as m, count(*) over () as n from p group by m having count(*) like '_' order by m",
		)
	})

	t.Run("should order by the position of a number, and by its alias after a *", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select g, row_number() over (order by n, k) from p order by 2 desc limit 2",
			"select g, row_number() over (partition by g order by k) from p order by 1, 2 desc limit 2",
			"select *, row_number() over (order by n, k) as x from p order by x limit 3",
			"select *, count(*) over (), row_number() over (order by n, k) from p order by 7 desc limit 3",
			"select *, row_number() over (partition by g order by n, k) as x from p order by 2, x desc limit 3",
			// The name is that of the column of the *.
			"select *, row_number() over (order by g, k) as n from p order by n, k limit 3",
			"select *, count(*) over () as n from p order by n, k",
			"select a.*, row_number() over (order by b.v, a.k, b.k) as y from p a join c b on b.p = a.k order by y desc limit 2",
			"select a.*, count(*) over (), row_number() over (order by b.v, a.k, b.k) from p a join c b on b.p = a.k order by 7 desc limit 2",
			"select g as x, count(*) over () from p group by x order by x",
			// Inside a larger term the name is that of the column.
			"select g, count(*) over () as n from p group by g order by max(n) desc, g limit 2",
			"select n + 1, count(*) over () as n from p group by n + 1 order by n + 1",
			"select n / 2, count(*) over (), count(*) as c from p group by 1 order by 3 desc, 1",
		)
	})

	t.Run("should number the rows of a table by a primary key of several columns", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select a, b, row_number() over (order by a, b), count(*) over () from m order by a, b",
			"select a, b, row_number() over (order by b, a desc) as rn from m order by rn desc limit 4",
			"select a, b, row_number() over (order by n desc, a, b) from m where a > 1 order by b, a limit 3",
			// The partition holds the rest of the key.
			"select a, b, row_number() over (partition by a order by b desc) as rn from m order by a, rn",
			"select a, b, row_number() over (partition by b order by n, a) as rn from m order by rn, b limit 4",
			"select a, b, row_number() over (partition by b, a order by n) from m order by b desc, a",
			"select p.k, m.b, row_number() over (partition by p.g order by m.n, m.b, m.a, p.k) as rn, count(*) over () from p left join m on m.a = p.k order by p.g, rn",
			"select x.a, x.b, y.b, row_number() over (order by y.b, x.b, x.a, y.a) as rn from m as x join m as y on y.a = x.a order by rn limit 7",
			"select a, count(*) over (), max(b) from m group by a order by a",
		)
	})

	t.Run("should give each of several windows its own order and partitions", func(t *testing.T) {
		ordered(t, windowDuo(t, 0),
			"select k, row_number() over (order by k), row_number() over (order by k desc), row_number() over (partition by g order by n, k), count(*) over () from p order by k",
			"select k, row_number() over (order by n, k) as a, row_number() over (order by n, k) as b, row_number() over (partition by n order by k) as c from p order by b limit 5",
			"select k, row_number() over (partition by g order by k) as a, row_number() over (partition by n order by g, k) as b from p order by b, a, k",
		)
	})

	t.Run("should vary the order of rows without ORDER BY, and of those that tie, and give the numbers of SQLite", func(t *testing.T) {
		d := windowDuo(t, 0)
		for _, src := range []string{
			"select k, count(*) over () from p",
			"select k, count(*) over () from p where n > 1",
			"select k, row_number() over (partition by g order by n, k) from p",
			"select k, n, row_number() over (order by g, k) from p order by n",
			"select p.k, c.k, row_number() over (order by p.k, c.k) from p left join c on c.p = p.k",
			"select p.k, c.k, count(*) over () from p left join c on c.p = p.k order by v",
			"select g, count(*) over () from p group by g",
		} {
			orders := map[string]bool{}
			for seed := range uint64(12) {
				d.i.e.SetSeed(seed)
				got := d.i.query(src)
				is.Equal(t, d.o.run(t, src).String(), got.String(), src)
				d.i.e.SetSeed(seed)
				rows, err := givenRows(t, d.i, src)
				is.NotError(t, err)
				orders[fmt.Sprint(rows)] = true
			}
			is.Equal(t, 2, len(orders), src)
		}
	})

	t.Run("should name the columns as SQLite does", func(t *testing.T) {
		windowDuo(t, 0).run("select count( * ) over (), Row_Number() OVER (order by k) from p").ok()
	})

	t.Run("should give SQLite's too many terms in ORDER BY clause above 2,000 terms of a window, after resolving names", func(t *testing.T) {
		d := windowDuo(t, 0)
		number := func(partitions, orders int) string {
			by := ""
			if partitions > 0 {
				by = "partition by g" + strings.Repeat(", g", partitions-1) + " "
			}
			return "row_number() over (" + by + "order by " + strings.Repeat("n, ", orders-1) + "k)"
		}
		ordered(t, d, "select "+number(0, 2000)+" from p order by k", "select "+number(1000, 1000)+" from p order by k",
			"select "+number(0, 1500)+", "+number(700, 1300)+" from p order by k")
		for _, src := range []string{
			"select " + number(0, 2001) + " from p order by k",
			"select " + number(1000, 1001) + " from p order by k",
			"select k, " + number(0, 1) + ", " + number(2000, 1) + " from p order by k limit 0",
			"select " + number(0, 2001) + ", nope from p",
			"select " + number(0, 2001) + " from p where nope = 1",
			"select " + number(0, 2001) + " from p order by nope",
			"select " + number(0, 2001) + " from nope",
		} {
			want := d.o.runAsWritten(t, src).err
			is.True(t, want != "")
			is.Equal(t, want, d.i.query(src).err)
		}
	})

	t.Run("should refuse a row whose record in a sort of SQLite can be over the length limit, and run without the long column", func(t *testing.T) {
		d := newDuo(t, 1000, "create table t (k int primary key, s text) strict, without rowid",
			"insert into t values (1, '"+strings.Repeat("x", 600)+"')", "insert into t values (2, 'y')")
		for _, src := range []string{
			"select k, s, row_number() over (order by s, k) from t order by k",
			"select k, row_number() over (partition by s order by k) from t order by k",
			"select k, s, lower(s), count(*) over () from t where k = 1",
			"select s, lower(s), count(*) over () from t group by s order by s",
			"select max(s) as m, k, count(*) over () from t group by k order by m, k",
			"select max(s), k, count(*) over () from t group by k order by lower(max(s)), k",
			"select k, max(s) is null, max(s) is not null, count(*) over () from t group by k",
			"select k, max(s) is null as a, count(*) over () from t group by k order by a, k",
			// SQLite computes the list of the first row, which the second one drops.
			"select k, s || s, count(*) over () from t order by k desc limit 1",
			"select k, s || s, row_number() over (order by k) from t order by k desc limit 1",
			"select k, max(s) || max(s), count(*) over () from t group by k order by k desc limit 1",
			// Each match makes the text longer.
			"select k, replace('" + strings.Repeat("m", 20) + "', 'm', '" + strings.Repeat("z", 40) + "'), replace('" + strings.Repeat("n", 20) + "', 'n', '" + strings.Repeat("z", 40) + "'), row_number() over (order by k) from t where k = 2 order by k desc limit 1",
			// SQLite allocates more for the characters of a set than they have, also for a row that the LIMIT drops.
			"select k, trim('a', iif(k = 1, '" + strings.Repeat("x", 130) + "', 'x')), count(*) over () from t order by k desc limit 1",
			// SQLite takes the column of a term of GROUP BY beside the aggregates.
			"select s is null, max('" + strings.Repeat("z", 450) + "'), count(*) over () from t group by s is null",
			// Many short values are long together.
			"select " + strings.Repeat("9000000000000000000, ", 150) + "count(*) over () from t where k = 2 order by k",
			"select " + strings.Repeat("'a', ", 600) + "count(*) over () from t where k = 2 order by k",
			// It has NULL for the division by zero, and goes on to the ELSE.
			"select k, case when 1 / (k - 1) = 1 then '' else s || s end, row_number() over (order by k) from t order by k desc limit 1",
		} {
			got := d.i.query(src)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: window function over a row over the length limit; leave out a long column (at offset %v)", max(strings.Index(src, "row_number"), strings.Index(src, "count"))), got.message, src)
		}
		// The random bytes choose the long value: for a row that is given, one that a LIMIT drops, a sort, and a group.
		for _, src := range []string{
			"select k, s, case when hex(randomblob(1)) = '00' then '' else s end, row_number() over (order by k) from t order by k desc",
			"select k, case when hex(randomblob(1)) = '00' then '' else s || '" + strings.Repeat("z", 399) + "' end as r, row_number() over (order by k) from t order by r, k",
			"select k, s, case when hex(randomblob(1)) = '00' then '' else s end, row_number() over (order by k) from t order by k desc limit 1",
			"select k, strftime('%' || hex(randomblob(2))) is null, case hex(randomblob(1)) when '00' then '' else s || s end, count(*) over () from t order by k desc limit 1",
			"select k, s, min('00000001" + strings.Repeat("z", 500) + "', hex(randomblob(4))), row_number() over (order by k) from t order by k desc",
			"select k, hex(randomblob(300)), case when hex(randomblob(1)) = '00' then '' else hex(randomblob(300)) end, count(*) over () from t group by k order by k desc",
			"select k, count(*) over () from t group by k order by k desc, case when hex(randomblob(1)) = '00' then '' else iif(max(k) = 1, '" + strings.Repeat("z", 600) + "', '') end, lower(case when hex(randomblob(1)) = '00' then '' else iif(max(k) = 1, '" + strings.Repeat("z", 600) + "', '') end) limit 1",
		} {
			is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, src).err, src)
			got := d.i.query(src)
			is.True(t, strings.Contains(got.message, "window function over a row over the length limit; leave out a long column"), src, got.message)
			is.Equal(t, 0, len(got.before), src)
		}
		ordered(t, d, "select k, coalesce(hex(randomblob(k)), ''), count(*) over () from t order by k",
			"select k, case when k > 1 then hex(randomblob(k)) end, row_number() over (order by k) from t order by k",
			"select k, max(hex(randomblob(k))), count(*) over () from t group by k order by k",
			// The bound of a value takes as long as the expression is, however deep.
			"select k, "+strings.Repeat("replace('x', 'x', ", 40)+"'x'"+strings.Repeat(")", 40)+", count(*) over () from t order by k")
		ordered(t, d, "select k, s, row_number() over (order by k) from t order by k", "select k, s, count(*) over () from t order by k",
			"select k, row_number() over (order by k) from t order by k", "select k, count(*) over () from t group by k order by k")
	})

	t.Run("should order groups by an aggregate alone", func(t *testing.T) {
		ordered(t, windowDuo(t, 0), "select g, count(*) over () from p group by g order by max(k) desc",
			"select p.g, max(p.k), count(*) over () from p join c on c.p = p.k group by p.g order by max(p.k)",
			"select g, hex(randomblob(max(k))) is null, count(*) over () from p group by g order by max(k)")
	})

	t.Run("should draw random bytes for the rows that it gives alone", func(t *testing.T) {
		d := windowDuo(t, 0)
		for _, tc := range []struct {
			src   string
			draws int
		}{
			{"select k, hex(randomblob(4)), count(*) over () from p order by k limit 2", 2},
			{"select k, randomblob(1000000), row_number() over (order by n, k), row_number() over (order by k) from p order by k limit 1", 1},
			{"select k, hex(randomblob(k * 0 + 4)), count(*) over () from p order by k limit 1", 1},
			{"select g, hex(randomblob(4)), count(*) over () from p group by g order by g limit 1", 1},
			// One for each of the four groups, as without the window function.
			{"select g, max(g) || hex(randomblob(4)) as r, count(*) over () from p group by g order by r, g", 4},
			{"select g, max(g) || hex(randomblob(4)) as r from p group by g order by r, g", 4},
		} {
			before, _ := d.i.random.drawn()
			got := d.i.query(tc.src)
			is.Equal(t, "", got.err, got.message)
			after, _ := d.i.random.drawn()
			is.Equal(t, tc.draws, after-before, tc.src)
		}
	})

	t.Run("should compute the terms of GROUP BY again from the row that stands for the group", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real) strict, without rowid",
			"insert into t values (1, -1.0)", "insert into t values (2, 1.0)")
		for _, src := range []string{
			"select r * 0.0, count(*) over () from t group by r * 0.0",
			"select r * 0.0, max(k), count(*) over () from t group by r * 0.0",
			"select r * 0.0, r * 0.0, max(k), count(*) over () from t group by r * 0.0",
			"select r * 0.0 as z, max(k), count(*) over () from t group by r * 0.0 order by z",
			"select r * 0.0 as z, max(k) as m, count(*) over () from t group by r * 0.0 order by m, z",
			"select r * 0.0, min(k), count(*) over () from t group by r * 0.0",
		} {
			for _, seed := range []uint64{0, 2} {
				d.i.e.SetSeed(seed)
				is.EqualSlice(t, d.o.runAsWritten(t, src).rows, d.i.query(src).rows, src)
			}
		}
	})

	t.Run("should give the errors of the names of SQLite", func(t *testing.T) {
		d := windowDuo(t, 0)
		for _, src := range []string{
			"select k, row_number() over (order by zz) from p",
			"select k, row_number() over (partition by zz order by k) from p",
			"select k, row_number() over (partition by zz order by yy) from p",
			"select k, row_number() over (partition by zz, xx order by yy, ww) from p",
			"select k, row_number() over (partition by hex(zz), g order by lower(yy) || 'x', ww) from p",
			"select k, row_number() over (order by zz), yy from p",
			"select k, row_number() over (order by k) as rn from p order by zz",
			"select k, row_number() over (order by k) as rn, zz from p where rn = 1",
			"select k, row_number() over (order by rn) as rn from p",
			"select k as q, row_number() over (order by q) from p",
			"select k, row_number() over (order by k) as rn from p where rn = 1",
			"select k, row_number() over (order by k) as rn from p where rn is null",
			"select k, row_number() over (order by k) as rn from p where rn is null and zz = 1",
			"select k, count(*) over () as z from p where z is null and (zz is null and yy is null)",
			"select g, count(*) over () as z from p group by z",
			"select g, count(*) over () as z from p group by g, z + 1",
			"select g, count(*) over () as z from p group by z, zz",
			"select g, count(*) over () as z from p group by zz, z",
			"select g, count(*) over () as z from p group by z, 9",
			"select g, count(*) over () as z from p group by 9, z",
			"select g, count(*) over () as z from p group by g order by max(z)",
			"select g, count(*) over () as z from p group by g order by count(z + nope)",
			"select g, count(*) over () as z from p group by g, 9 order by max(z), 7",
			"select sum(k) as c, count(*) over () as z from p group by z, c",
			"select sum(k) as c, count(*) over () as z from p group by c, z",
			"select sum(k) as c, count(*) over () as z from p group by 1, 2",
			"select k, row_number() over (order by k) as rn from p where hex(rn) = 'a' and zz is null",
			"select k, count(*) over () as n1 from p where n1 = 1",
			"select g, count(*) over () as n1 from p group by g having max(n1) = 1",
			"select count(*) over () as n1 from p group by n1",
			"select p.k, count(*) over () as n1 from p join c on c.p = p.k and n1 = 1",
			"select p.k, count(*) over () as n1 from p left join c on c.p = p.k and n1 = 1",
			"select p.k, row_number() over (order by k) from p join c on c.p = p.k",
			"select count(*) over () from q",
			"select row_number() over (order by k) from q",
			"select k, row_number() over (order by q.k) from p",
		} {
			got, want := d.i.query(src), d.o.runAsWritten(t, src)
			is.True(t, want.err != "", src)
			is.Equal(t, want.err, got.err, src+" "+got.message)
			is.Equal(t, want.offset, got.offset, src)
		}
	})

	t.Run("should compute the select list of the rows that LIMIT leaves, and the terms of a window of every row", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, z int) strict, without rowid", "insert into t values (1, 1)", "insert into t values (2, 1)", "insert into t values (3, 0)")
		got := d.i.query("select k, 1 / z, count(*) over () from t order by k")
		is.Error(t, expr.ErrDivisionByZero, got.eval)
		is.EqualSlice(t, []string{"1,1,3", "2,1,3"}, got.before)
		is.EqualSlice(t, []string{"1,1,3", "2,1,3"}, d.i.query("select k, 1 / z, count(*) over () from t order by k limit 2").rows)
		for _, src := range []string{
			"select k, row_number() over (order by 1 / z, k) from t order by k limit 1",
			"select k, row_number() over (partition by 1 / z order by k) from t order by k limit 1",
			"select k, count(*) over () from t where 1 / z = 1 order by k limit 1",
		} {
			got := d.i.query(src)
			is.Error(t, expr.ErrDivisionByZero, got.eval, src)
			is.Equal(t, 0, len(got.before), src)
		}
	})

	t.Run("should read nothing for LIMIT 0", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, z int) strict, without rowid", "insert into t values (1, 0)")
		got := d.i.query("select row_number() over (order by 1 / z, k) from t order by k limit 0")
		is.Equal(t, "", got.err)
		is.Equal(t, 0, len(got.rows))
	})
}

// TestEngine_windowBody runs window functions in a CTE or a subquery in FROM, and around one.
func TestEngine_windowBody(t *testing.T) {
	// ordersAs runs each statement on d, and ordered on the tables of [windowDuo], in several directions, whose rows come in SQLite's order.
	ordersAs := func(t *testing.T, d *duo, srcs ...string) {
		t.Helper()
		for _, src := range srcs {
			for seed := range uint64(6) {
				d.i.e.SetSeed(seed)
				got, want := d.i.query(src), d.o.runAsWritten(t, src)
				is.Equal(t, "", want.err, src)
				is.Equal(t, want.String(), got.String(), src+" "+got.message)
				is.EqualSlice(t, want.rows, got.rows, src)
			}
		}
	}
	ordered := func(t *testing.T, srcs ...string) {
		t.Helper()
		ordersAs(t, windowDuo(t, 0), srcs...)
	}

	t.Run("should give the latest rows of each group", func(t *testing.T) {
		ordered(t,
			"with ranked as (select p.*, row_number() over (partition by g order by n desc, k) as rn from p) select k, g, n from ranked where rn = 1 order by k",
			"select k, g, n from (select *, row_number() over (partition by g order by n desc, k) as rn from p) where rn = 1 order by g, k limit 3",
			"select k, g, rn from (select k, g, row_number() over (partition by g order by n desc, k) as rn from p) where rn <= 2 order by g, rn, k",
			"select * from (select k, g, row_number() over (partition by g order by n desc, k) as rn from p where n is not null) where rn >= 2 and rn <= 3 order by k desc",
			"select k, g from (select k, g, row_number() over (partition by g order by n desc, k) as rn from p) where rn = 1 and g is not null order by k",
			"select k from (select k, row_number() over (order by n desc, k) as rn from p) where rn > 2 and rn <= 5 order by rn",
			"select a, b from (select a, b, row_number() over (partition by a order by n desc, b) as rn from m) where rn = 1 order by a, b limit 2",
			"with r(x, y, z) as (select k, g, row_number() over (partition by g order by k desc) from p) select x, y from r where z = 1 order by y, x",
		)
	})

	t.Run("should run in the arms of UNION ALL and UNION, each over the rows of its own arm", func(t *testing.T) {
		const latest = "row_number() over (partition by g order by n desc, k)"
		ordered(t,
			"select k, count(*) over () as c from p where n = 3 union all select k, count(*) over () from c order by c, k",
			"select k, "+latest+" as rn from p union select k, row_number() over (order by k) from c order by rn, k limit 5",
			"select k, g from (select p.*, "+latest+" as rn from p) where rn = 1 union all select k, v from c where k < 3 order by k, g",
			"with r as (select k, g, "+latest+" as rn from p) select k from r where rn = 1 union select k from r where rn = 2 and g = 'a' order by k",
			"select g, count(*) as n, count(*) over () as c from p group by g union all select v, count(*), count(*) over () from c group by v order by 1, 2, 3",
		)
	})

	t.Run("should see every row of a compound", func(t *testing.T) {
		const both = "(select k, g, n from p union all select k, v, p from c)"
		ordered(t,
			"select k, g, n, count(*) over () as c from "+both+" where k < 5 order by k, g, n limit 3",
			"select k, g, n from (select k, g, n, row_number() over (partition by g order by n desc, k) as rn from "+both+") where rn = 1 order by k, g, n",
			"with a as (select k, g from p union select k, v from c), r as (select k, g, row_number() over (partition by k order by g desc) as rn from a) select k, g from r where rn = 1 order by k, g limit 4",
			"select rn, count(*) as c from (select row_number() over (partition by g order by k, n) as rn from "+both+") group by rn order by rn",
		)
	})

	t.Run("should take functions and CAST in the terms of a window, and a column that was added", func(t *testing.T) {
		ordered(t,
			"select k, row_number() over (partition by upper(g) order by cast(r as int) desc, abs(k - 4), k) as rn from p order by k",
			"select k, length(g) as l, row_number() over (partition by typeof(n) order by hex(b), k) as rn, count(*) over () from p order by k",
			"select x, count(*) as c from (select upper(g) as x, row_number() over (partition by upper(g) order by k) as rn from p) where rn < 3 and x like 'a%' group by x order by x",
			"select k from (select k, row_number() over (partition by g order by k) as rn from p) where rn = 1 and k in (select k from c) order by k",
		)
		d := newDuo(t, 0, "create table t (k int primary key) strict, without rowid", "insert into t values (1), (2)",
			"alter table t add column g text default 'a'", "insert into t values (3, 'b'), (4, 'a'), (5, null)")
		ordersAs(t, d, "select k, g, row_number() over (partition by g order by k desc) as rn from t order by k",
			"select k, g from (select t.*, row_number() over (partition by g order by k desc) as rn from t) where rn = 1 order by g, k")
	})

	t.Run("should ask for the primary key beside a unique column that takes NULL, which changes no number", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, code int unique, g int) strict, without rowid",
			"insert into t values (1, 30, 1), (2, 10, 1), (3, 20, 2), (4, 5, null)")
		const nullable = "; code is unique too, but several rows can have NULL there"
		for _, tc := range [][3]string{
			{"select k, row_number() over (order by code) as rn from t order by k", "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window" + nullable,
				"select k, row_number() over (order by code, k) as rn from t order by k"},
			{"select code, row_number() over (partition by g order by code desc) as rn from (select k, code, g from t) order by code", "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; order its window by k too; code does not count, since NULL is allowed there",
				"select code, row_number() over (partition by g order by code desc, k) as rn from (select k, code, g from t) order by code"},
			{"select code, row_number() over (order by code) as rn from (select distinct code, g from t) order by code",
				"row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; order its window by g too",
				"select code, row_number() over (order by code, g) as rn from (select distinct code, g from t) order by code"},
		} {
			got := d.i.query(tc[0])
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc[1], strings.Index(tc[0], "row_number")), got.message)
			rewritten := d.i.query(tc[2])
			is.Equal(t, "", rewritten.err, rewritten.message)
			is.EqualSlice(t, d.o.runAsWritten(t, tc[0]).rows, rewritten.rows, tc[0])
		}
	})

	t.Run("should count the rows of the body, whatever the conditions and the LIMIT around it", func(t *testing.T) {
		ordered(t,
			"select k, total from (select k, n, count(*) over () as total from p) order by k limit 3",
			"select k, total from (select k, n, count(*) over () as total from p) where n = 3 order by k limit 2",
			"with page as (select k, count(*) over () as total from p where n > 1) select * from page order by k desc limit 2",
			"select k, total from (select k, count(*) over () as total from p order by k limit 3) where k > 1 order by k",
			"select g, c, total from (select g, count(*) as c, count(*) over () as total from p group by g) where c > 1 order by g",
			"select k, count(*) over () as shown, total from (select k, n, count(*) over () as total from p) where n = 3 order by k limit 2",
		)
	})

	t.Run("should take a body with a join, and join, group, and aggregate no more than any body", func(t *testing.T) {
		ordered(t,
			"select p, v from (select c.p, c.v, c.k, row_number() over (partition by p.g order by c.k desc, p.k) as rn from p join c on c.p = p.k) where rn = 1 order by p",
			"select k, c from (select p.k, c.k as c, row_number() over (partition by p.k order by c.k desc) as rn from p left join c on c.p = p.k) where rn = 1 order by k",
			"select g, max(rn) from (select g, row_number() over (partition by g order by k) as rn from p) group by g order by g",
			"select count(*), sum(rn) from (select k, row_number() over (partition by g order by k) as rn from p) where rn > 1",
			"select distinct rn from (select row_number() over (partition by g order by k) as rn from p) order by rn desc limit 2",
			"select k, rn from (select k, row_number() over (order by g, k) as rn from p) where k in (select p from c) and rn > 1 order by k",
			"select x from (select x, rn from (select k as x, row_number() over (partition by g order by n, k) as rn from p) where rn < 3) where rn > 1 order by x",
		)
	})

	t.Run("should number and count the rows of a body", func(t *testing.T) {
		ordered(t,
			"with groups as (select g, count(*) as c from p group by g) select g, c, row_number() over (order by c desc, g) as pos from groups order by pos",
			"select g, row_number() over (order by c desc, g) as pos, count(*) over () from (select g, count(*) as c from p group by g) where c > 1 order by g limit 2",
			"select k, row_number() over (partition by g order by n, k) from (select k, g, n from p order by k desc limit 6) order by k",
			"select k, row_number() over (order by n, k) from (select k, n from p where n > 1) order by k",
			"select g, row_number() over (order by g desc) as x from (select distinct g from p) order by x limit 2",
			"with recent as (select * from p order by n desc, k limit 5), ranked as (select k, g, row_number() over (partition by g order by n desc, k) as rn from recent) select k, g from ranked where rn = 1 order by k",
			"select n, m, row_number() over (order by m, n) from (select n, max(k) as m from p group by n) order by m, n",
			// The number tells the rows apart, so it ends the order of a LIMIT.
			"select c, pos from (select g, c, row_number() over (order by c desc, g) as pos from (select g, count(*) as c from p group by g)) order by pos",
			"select c, row_number() over (order by c desc, g) as pos from (select g, count(*) as c from p group by g) order by pos limit 2",
			"select k, row_number() over (partition by x order by k) as rn from (select k, n + 1 as x from p) order by x, rn limit 5",
			"select x, k, row_number() over (partition by x order by k) as rn from (select k, n + 1 as x from p) order by x desc, rn limit 5",
			"select k, row_number() over (partition by x order by k) as rn from (select k, n + 1 as x from p order by k limit 7) order by x, rn limit 5",
		)
	})

	t.Run("should draw the order of a body, and keep it where the rows around it tie", func(t *testing.T) {
		d := windowDuo(t, 0)
		for _, src := range []string{
			"select k from (select k, count(*) over () as total from p)",
			"select k, row_number() over (order by k) from (select k, n from p order by k desc limit 4)",
			"select k, n, count(*) over () from (select k, n from p order by k limit 6) order by n",
		} {
			orders := map[string]bool{}
			for seed := range uint64(12) {
				d.i.e.SetSeed(seed)
				got, want := d.i.query(src), d.o.runAsWritten(t, src)
				is.Equal(t, want.String(), got.String(), src+" "+got.message)
				orders[strings.Join(got.rows, " ")] = true
			}
			drawn := 1
			if !strings.Contains(src, "limit") {
				drawn = 2
			}
			is.Equal(t, drawn, len(orders), src)
		}
	})

	t.Run("should look up the names and give the errors of SQLite", func(t *testing.T) {
		d := windowDuo(t, 0)
		for _, src := range []string{
			"select rn from (select row_number() over (partition by nope order by k) as rn from p)",
			"select nope from (select k, row_number() over (order by k) as rn from p)",
			"select k from (select k, row_number() over (order by k) from p) where rn = 1",
			"select rn from (select k as rn, row_number() over (order by k) as rn from p) where rn = 1 order by rn",
			`select "row_number() over (order by k)" from (select k, row_number() over (order by k) from p) order by k`,
			"select max(row_number) from (select k, row_number() over (order by k) as row_number from p) where nope = 1",
		} {
			got, want := d.i.query(src), d.o.runAsWritten(t, src)
			is.Equal(t, want.err, got.err, src+" "+got.message)
			if want.err == "" {
				is.EqualSlice(t, want.rows, got.rows, src)
			}
		}
	})
}

// TestEngine_windowOrder pins that the numbers never depend on the plan of SQLite: a window whose order
// can tie is refused, by the rule of a LIMIT.
func TestEngine_windowOrder(t *testing.T) {
	d := windowDuo(t, 0)
	for _, tc := range []struct{ src, what, at string }{
		{"select row_number() over (order by n) from p", "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window", "row_number"},
		{"select row_number() over (partition by g order by n desc) from p", "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window", "row_number"},
		{"select row_number() over (order by k + 0) from p", "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window", "row_number"},
		{"select row_number() over (order by p.k) from p join c on c.p = p.k", "row_number under an ORDER BY that can tie; add c.k to the ORDER BY of its window", "row_number"},
		{"select row_number() over (order by v) from p left join c on c.p = p.k", "row_number under an ORDER BY that can tie; add p.k, c.k to the ORDER BY of its window", "row_number"},
		{"select row_number() over (order by a) from m", "row_number under an ORDER BY that can tie; add b to the ORDER BY of its window", "row_number"},
		{"select row_number() over (partition by n order by n desc) from m", "row_number under an ORDER BY that can tie; add a, b to the ORDER BY of its window", "row_number"},
		{"select row_number() over (order by b) from m where a = 1", "row_number under an ORDER BY that can tie; add a to the ORDER BY of its window", "row_number"},
		{"select row_number() over (order by m.b, p.k) from p join m on m.a = p.k", "row_number under an ORDER BY that can tie; add m.a to the ORDER BY of its window", "row_number"},
		{"select a, b, row_number() over (partition by a order by b) as rn from m order by rn, b limit 2", "LIMIT under an ORDER BY that can tie; add a to the ORDER BY, so that it holds the primary key a, b of m", "2"},
		{"select k, row_number() over (order by k), row_number() over (order by n) from p where k = 1", "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window", "row_number() over (order by n)"},
		{"select k, count(*) over () from p limit 2", "LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of p, such as its primary key k", "2"},
		{"select k, row_number() over (order by k) from p order by n limit 2", "LIMIT under an ORDER BY that can tie; add the columns of a unique key of p to the ORDER BY, such as its primary key k", "2"},
		{"select k, row_number() over (partition by g order by k) as rn from p order by rn limit 2", "LIMIT under an ORDER BY that can tie; add the columns of a unique key of p to the ORDER BY, such as its primary key k", "2"},
		{"select k, row_number() over (order by case when n = 1 then 1 else 'x' end, k) from p", "values of several types in ORDER BY" + expr.OneType, "case"},
		{"select k, row_number() over (partition by case when n = 1 then 1 else 'x' end order by k) from p", "values of several types in PARTITION BY" + expr.OneType, "case"},
	} {
		got := d.i.query(tc.src)
		is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc.what, strings.LastIndex(tc.src, tc.at)), got.message, tc.src)
	}

	t.Run("should take more terms than a spool sorts by", func(t *testing.T) {
		terms := strings.Repeat("n, g, ", 600)
		d.run("select k, row_number() over (partition by " + terms + "r order by b, k) from p order by k").ok()
		d.run("select k, row_number() over (order by n desc, " + terms + "k) from p order by k").ok()
	})
}

func TestEngine_windowSpool(t *testing.T) {
	fill := func(t *testing.T, limit int64) *instance {
		t.Helper()
		i := newInstance(t, engine.Options{})
		i.close()
		i.spoolLimit = limit
		i.open(true, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, s text) strict, without rowid").err)
		for k := range 100 {
			is.Equal(t, "", i.exec(fmt.Sprintf("insert into t values (%v, '%v')", k, strings.Repeat("x", 1000))).err)
		}
		return i
	}

	t.Run("should charge the rows that it holds to the budget of the statement", func(t *testing.T) {
		i := fill(t, 50_000)
		for _, src := range []string{
			"select s, count(*) over () from t",
			"select s, count(*) over () from t order by k",
			"select s, row_number() over (order by k) from t order by k limit 1",
			"select k, row_number() over (order by s, k) from t order by k limit 1",
			"select s, count(*) over () from t group by k, s",
		} {
			_, err := givenRows(t, i, src)
			is.Error(t, core.ErrSpoolLimit, err, src)
		}
	})

	t.Run("should hold the rows of a LIMIT alone beside a count, and no column that the statement does not use", func(t *testing.T) {
		i := fill(t, 50_000)
		for _, src := range []string{
			"select k, s, count(*) over () from t order by k limit 2",
			"select k, count(*) over () from t where s > '' order by k limit 2",
			"select k, count(*) over (), row_number() over (order by k) from t where s > '' order by k limit 2",
		} {
			is.Equal(t, 2, len(i.query(src).rows), src)
		}
	})

	t.Run("should hold the rows in either direction by the same budget", func(t *testing.T) {
		// The rows fit once, and not twice.
		i := fill(t, 150_000)
		for seed := range uint64(8) {
			i.e.SetSeed(seed)
			_, err := givenRows(t, i, "select s, row_number() over (order by k) from t")
			is.Error(t, core.ErrSpoolLimit, err)
			is.Equal(t, 100, len(i.query("select s, count(*) over () from t").rows))
		}
	})

	t.Run("should give the same rows from Go and from the temporary database", func(t *testing.T) {
		d := windowDuo(t, 0)
		for _, buffer := range []int64{0, 1, 100, 1 << 20} {
			d.i.e.SetSortBuffer(buffer)
			for _, src := range []string{
				"select k, count(*) over () from p order by n, k limit 3",
				"select k, row_number() over (partition by g order by n desc, k) as rn, count(*) over () from p order by rn, k",
				"select g, count(*) over (), sum(n) from p group by g order by g",
			} {
				got := d.i.query(src)
				is.EqualSlice(t, d.o.runAsWritten(t, src).rows, got.rows, src)
			}
		}
	})
}

// TestEngine_windowAdvice follows the message of each refusal of a function over a window: the
// statement that it tells to write runs, and gives the rows that SQLite gives for the refused one once
// the application has done its part.
func TestEngine_windowAdvice(t *testing.T) {
	const (
		other       = "window function other than row_number and count(*) over (); select the rows with the terms of the window in ORDER BY, and compute the value in the application"
		aggregate   = "aggregate over a window; select it in a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY"
		filter      = "FILTER beside OVER; write the condition in the WHERE of a statement of its own"
		inFrom      = "in a subquery in FROM, with the primary key or the terms of GROUP BY, each value that the rest reads, and an alias for each column that is no name, and "
		apart       = "put the SELECT, without DISTINCT, ORDER BY, and LIMIT, " + inFrom
		around      = ", with those clauses, in a SELECT around it, whose ORDER BY ends with that key if it has a LIMIT"
		sorted      = "put the SELECT, without ORDER BY and LIMIT, " + inFrom + "in a SELECT around it select the expression with an alias, order by the alias and then by that key, and write any LIMIT"
		aliased     = "expression with the alias of a window function in ORDER BY; " + sorted + ", or give the function another alias if the name is that of a column"
		larger      = "expression with a window function in ORDER BY; " + sorted
		operand     = "window function in an expression; " + apart + "compute the expression" + around
		outside     = "window function outside the select list; " + apart + "write what reads it" + around
		below       = "window function outside the select list; select it, with an alias, beside the primary key and what the rest of the SELECT reads, in a subquery in FROM, and write the SELECT, with the alias in its place, around it"
		alone       = "window function outside the select list; select it as a column in a statement of its own, and write what it gives as arguments"
		distinct    = "DISTINCT with a window function; " + apart + "write DISTINCT and those clauses in a SELECT around it, whose ORDER BY has its whole list if it has a LIMIT"
		counted     = "count(*) over () in ORDER BY; leave it out, since every row has the same count, and with a LIMIT order by columns that tell the rows apart, such as a primary key"
		grouped     = "row_number with GROUP BY; put the SELECT, without the window function, ORDER BY, and LIMIT, " + inFrom + "number its rows, by an ORDER BY of the window that ends with those terms, with those clauses, in a SELECT around it, whose ORDER BY ends with those terms too if it has a LIMIT"
		numbered    = "row_number with GROUP BY; put the SELECT, without what reads the window function, ORDER BY, and LIMIT, " + inFrom + "number its rows, by an ORDER BY of the window that ends with those terms, in a SELECT around it, which is in a subquery in FROM too, and write what reads the number, with those clauses, in a SELECT around that, whose ORDER BY has an alias for each expression, and ends with those terms if it has a LIMIT"
		one         = "window function beside an aggregate without GROUP BY; write 1 in place of it, since there is one row, and apply a LIMIT in the application"
		oneRow      = "window function beside an aggregate without GROUP BY; leave it out, since there is one row, or, where a UNION or a SELECT around it needs the column, write its value for that row, such as 1 for count(*) over (), and apply a LIMIT in the application"
		oneRowTwice = "DISTINCT with a window function beside an aggregate; leave out both, since there is one row, or, where a UNION or a SELECT around it needs the column, write the value of the window function for that row, such as 1 for count(*) over (), and apply a LIMIT in the application"
		armed       = "expression in ORDER BY; write the position that it has in the first SELECT with it in its list, as in ORDER BY 2, or, where no SELECT has it, read the compound in a subquery in FROM, and give it an alias in the list of the SELECT around that to order by"
		beside      = "window function and a column beside an aggregate without GROUP BY; leave out the window function, since there is one row, select the aggregate, and for min or max the columns of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and apply a LIMIT in the application"
		byNumber    = "window function in the ORDER BY of SELECT DISTINCT; put the SELECT, without DISTINCT, ORDER BY, and LIMIT, in a subquery in FROM, with an alias for each value of the list and each value that the ORDER BY reads, and row_number() OVER (PARTITION BY the list ORDER BY t) AS first, where t is the terms of the first window that has some, those of its PARTITION BY before the others, and then the primary key, and in a SELECT around it write WHERE first = 1, and the ORDER BY with an alias for each expression, then t, and any LIMIT; with GROUP BY, read all this from the groups in a subquery in FROM, where its terms stand for the primary key"
		grouping    = "window function in the list of EXISTS; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NOT NULL in place of the EXISTS, or, in the select list, select that subquery alone, with an alias, in a subquery in FROM, and write x.v IS NOT NULL in the SELECT around it, or, where the subquery has a column of the statement around it, read its rows for each row of that first, and write the primary keys of the rows for which it gives one in the list of an IN"
		decide      = "read the rows of the subquery in a statement of its own first, in the same transaction, and decide in the application whether it gives one; "
		gives       = ", with 1 for the parameter if it does, and 0 if not, or, where the subquery has a column of the statement around it, decide it for each row of that, and write the primary keys of the rows that meet the condition in the list of an IN"
	)
	d := windowDuo(t, 0)
	// each applies f to the columns of each row.
	each := func(f func(i int, row []string) []string) func([]string) []string {
		return func(rows []string) []string {
			var out []string
			for i, row := range rows {
				if r := f(i, strings.Split(row, ",")); r != nil {
					out = append(out, strings.Join(r, ","))
				}
			}
			return out
		}
	}
	number := func(s string) int {
		var n int
		_, _ = fmt.Sscan(s, &n)
		return n
	}
	// follow runs a further statement that a message tells to write.
	follow := func(src string, args ...int64) answer {
		got := d.i.query(src, args...)
		is.Equal(t, "", got.err, src)
		return got
	}
	// meeting gives the keys for which the query sub gives more than offset rows, as the list of an IN.
	meeting := func(keys []string, sub string, offset int) string {
		return strings.Join(slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
			return len(follow(sub, int64(number(key))).rows) <= offset
		}), ", ")
	}
	for _, tc := range []struct {
		refused, what, at, rewrite string
		// apply is what the message leaves to the application, with the rows of rewrite.
		apply func(rows []string) []string
		// misused is SQLite's error for the refused statement, which then has no rows to compare.
		misused string
	}{
		{refused: "select k, lag(k) over (order by n, k) from p order by n, k", what: other, at: "lag",
			rewrite: "select k from p order by n, k", apply: func(rows []string) []string {
				out := slices.Clone(rows)
				for i := range out {
					before := "null"
					if i > 0 {
						before = rows[i-1]
					}
					out[i] += "," + before
				}
				return out
			}},
		{refused: "select g, k, first_value(k) over (partition by g order by n desc, k) from p order by g, n desc, k", what: other, at: "first",
			rewrite: "select g, k from p order by g, n desc, k", apply: func(rows []string) []string {
				var group, first string
				return each(func(i int, row []string) []string {
					if i == 0 || row[0] != group {
						group, first = row[0], row[1]
					}
					return append(row, first)
				})(rows)
			}},
		{refused: "select k, n, rank() over (order by n) from p where n is not null order by n, k", what: other, at: "rank",
			rewrite: "select k, n from p where n is not null order by n, k", apply: func(rows []string) []string {
				var value, rank string
				return each(func(i int, row []string) []string {
					if i == 0 || row[1] != value {
						value, rank = row[1], fmt.Sprint(i+1)
					}
					return append(row, rank)
				})(rows)
			}},
		{refused: "select k, n, sum(n) over (order by k) from p where n is not null order by k", what: other, at: "sum",
			rewrite: "select k, n from p where n is not null order by k", apply: func(rows []string) []string {
				sum := 0
				return each(func(_ int, row []string) []string {
					sum += number(row[1])
					return append(row, fmt.Sprint(sum))
				})(rows)
			}},
		{refused: "select k, sum(k) over () from p order by k", what: aggregate, at: "sum",
			rewrite: "select k from p order by k", apply: func(rows []string) []string {
				sum := follow("select sum(k) from p").rows[0]
				return each(func(_ int, row []string) []string { return append(row, sum) })(rows)
			}},
		{refused: "select k, g, count(*) over (partition by g) from p order by k", what: aggregate, at: "count",
			rewrite: "select k, g from p order by k", apply: func(rows []string) []string {
				counts := map[string]string{}
				for _, row := range follow("select g, count(*) from p group by g").rows {
					g, n, _ := strings.Cut(row, ",")
					counts[g] = n
				}
				return each(func(_ int, row []string) []string { return append(row, counts[row[1]]) })(rows)
			}},
		{refused: "select k, 0 - row_number() over (order by k) as score from p order by score limit 3", what: operand, at: "row",
			rewrite: "select k, 0 - rn as score from (select k, row_number() over (order by k) as rn from p) order by score, k limit 3"},
		{refused: "select g, count(*) filter (where n > 2) over (partition by g) from p order by k",
			what: "FILTER beside a PARTITION BY; write the condition in the WHERE of a statement of its own, in the same transaction, with the terms of PARTITION BY in GROUP BY, and take a partition that it does not give as one without values", at: "count",
			rewrite: "select g, count(*) from p where n > 2 group by g", apply: func(rows []string) []string {
				var counted []string
				for _, g := range []string{`"a"`, `"b"`, "null", `"a"`, "null", `"A"`, `"a"`, `"b"`} {
					i := slices.IndexFunc(rows, func(row string) bool { return strings.HasPrefix(row, g+",") })
					if i < 0 {
						counted = append(counted, g+",0")
						continue
					}
					counted = append(counted, rows[i])
				}
				return counted
			}},
		{refused: "select k, count(*) filter (where n = 3) over () from p order by k", what: filter, at: "count",
			rewrite: "select k from p order by k", apply: func(rows []string) []string {
				n := follow("select count(*) from p where n = 3").rows[0]
				return each(func(_ int, row []string) []string { return append(row, n) })(rows)
			}},
		{refused: "select k, row_number() over w from p window w as (partition by g order by k) order by k",
			what: "named window; write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER", at: "row",
			rewrite: "select k, row_number() over (partition by g order by k) from p order by k"},
		{refused: "select k from p window w as (order by k) order by k",
			what: "WINDOW clause; leave it out, and write the window in the parentheses of OVER", at: "window",
			rewrite: "select k from p order by k"},
		{refused: "select k, row_number() over (order by k rows between 1 preceding and current row) from p order by k",
			what: "window frame of row_number; leave it out, since it decides nothing", at: "row_number",
			rewrite: "select k, row_number() over (order by k) from p order by k"},
		{refused: "select k, row_number(*) over (order by k) from p order by k", what: "* in row_number; write row_number()", at: "row",
			rewrite: "select k, row_number() over (order by k) from p order by k"},
		{refused: "select *, row_number() over () from p order by k",
			what: "row_number without ORDER BY in its window; add an ORDER BY with the columns of the primary key", at: "row",
			rewrite: "select *, row_number() over (order by k) from p order by k"},
		{refused: "select k, row_number() over (order by g, 1, k) from p order by k",
			what: "constant in a window; leave it out, since it orders and separates no rows", at: "1",
			rewrite: "select k, row_number() over (order by g, k) from p order by k"},
		{refused: "select k, row_number() over (order by n nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by n is null, n, k) from p order by k"},
		{refused: "select k, row_number() over (order by n desc nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by n is not null, n desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by n > 2 nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by case when n > 2 then 0 when n <= 2 then 0 else 1 end, n > 2, k) from p order by k"},
		{refused: "select k, row_number() over (order by n > k desc nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by case when n > k then 0 when n <= k then 0 else -1 end, n > k desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by n in (1, 2) nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by case when n in (1, 2) then 0 when n not in (1, 2) then 0 else 1 end, n in (1, 2), k) from p order by k"},
		{refused: "select k, row_number() over (order by n not in (3, null) desc nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, CASE WHEN the condition THEN 0 WHEN its opposite THEN 0 ELSE 1 END for NULLS LAST, and with ELSE -1 for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by case when n not in (3, null) then 0 when n in (3, null) then 0 else -1 end, n not in (3, null) desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by g like 'a' nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, (the text || the pattern) IS NULL for NULLS LAST and IS NOT NULL for NULLS FIRST, with the escape character, if there is one, after another ||, and CAST(... AS TEXT) around what is no text", at: "nulls",
			rewrite: "select k, row_number() over (order by g || 'a' is null, g like 'a', k) from p order by k"},
		{refused: "select k, row_number() over (order by g not like 'a%' desc nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, (the text || the pattern) IS NULL for NULLS LAST and IS NOT NULL for NULLS FIRST, with the escape character, if there is one, after another ||, and CAST(... AS TEXT) around what is no text", at: "nulls",
			rewrite: "select k, row_number() over (order by g || 'a%' is not null, g not like 'a%' desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by g like 'a' escape nullif(g, 'b') nulls last, k) from p where g in ('a', 'b') order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, (the text || the pattern) IS NULL for NULLS LAST and IS NOT NULL for NULLS FIRST, with the escape character, if there is one, after another ||, and CAST(... AS TEXT) around what is no text", at: "nulls",
			rewrite: "select k, row_number() over (order by g || 'a' || nullif(g, 'b') is null, g like 'a' escape nullif(g, 'b'), k) from p where g in ('a', 'b') order by k"},
		{refused: "select k, row_number() over (order by n like 1 desc nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, (the text || the pattern) IS NULL for NULLS LAST and IS NOT NULL for NULLS FIRST, with the escape character, if there is one, after another ||, and CAST(... AS TEXT) around what is no text", at: "nulls",
			rewrite: "select k, row_number() over (order by cast(n as text) || cast(1 as text) is not null, n like 1 desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by n is null nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; leave it out, since IS NULL and IS NOT NULL never give NULL", at: "nulls",
			rewrite: "select k, row_number() over (order by n is null, k) from p order by k"},
		{refused: "select k, row_number() over (order by n is not null desc nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; leave it out, since IS NULL and IS NOT NULL never give NULL", at: "nulls",
			rewrite: "select k, row_number() over (order by n is not null desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by n nulls first, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; leave it out, since NULL sorts first in ascending order and last in descending order without it", at: "nulls",
			rewrite: "select k, row_number() over (order by n, k) from p order by k"},
		{refused: "select k, row_number() over (order by n desc nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; leave it out, since NULL sorts first in ascending order and last in descending order without it", at: "nulls",
			rewrite: "select k, row_number() over (order by n desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by n > 2 desc nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; leave it out, since NULL sorts first in ascending order and last in descending order without it", at: "nulls",
			rewrite: "select k, row_number() over (order by n > 2 desc, k) from p order by k"},
		{refused: "select k, row_number() over (order by g || 'x' nulls last, k) from p order by k",
			what: "NULLS FIRST or NULLS LAST in a window; put a term before this one, IS NULL of it for NULLS LAST and IS NOT NULL for NULLS FIRST", at: "nulls",
			rewrite: "select k, row_number() over (order by g || 'x' is null, g || 'x', k) from p order by k"},
		{refused: "select k, row_number() over (order by n) from p where k in (3, 7) order by k",
			what: "row_number under an ORDER BY that can tie; add k to the ORDER BY of its window", at: "row",
			rewrite: "select k, row_number() over (order by n, k) from p where k in (3, 7) order by k"},
		{refused: "select a, b, row_number() over (order by b) from m where a = 6 order by b",
			what: "row_number under an ORDER BY that can tie; add a to the ORDER BY of its window", at: "row",
			rewrite: "select a, b, row_number() over (order by b, a) from m where a = 6 order by b"},
		{refused: "select k, row_number() over (order by k) * 10 from p order by k", what: operand, at: "row",
			rewrite: "select k, rn * 10 from (select k, row_number() over (order by k) as rn from p) order by k"},
		{refused: "select k, n from p where row_number() over (partition by n order by k) = 1 order by k", what: below, at: "row",
			rewrite: "select k, n from (select k, n, row_number() over (partition by n order by k) as rn from p) where rn = 1 order by k", misused: "1/1: misuse of window function row_number()"},
		{refused: "select g, count(*) from p group by g having count(*) over () > 1 order by g", what: outside, at: "count",
			rewrite: "select g, c from (select g, count(*) as c, count(*) over () as total from p group by g) where total > 1 order by g", misused: "1/1: misuse of window function count()"},
		{refused: "select g, count(*) from p group by g, row_number() over (order by k) order by g", what: below, at: "row",
			rewrite: "select g, count(*) from (select g, row_number() over (order by k) as rn from p) group by g, rn order by g", misused: "1/1: misuse of window function row_number()"},
		{refused: "select sum(row_number() over (partition by g order by k)) from p", what: below, at: "row",
			rewrite: "select sum(rn) from (select row_number() over (partition by g order by k) as rn from p)", misused: "1/1: misuse of window function row_number()"},
		{refused: "delete from p where row_number() over (order by k) = 1", what: alone, at: "row",
			rewrite: "select k, row_number() over (order by k) from p", misused: "1/1: misuse of window function row_number()"},
		{refused: "select k from p where k in (select k from c where row_number() over (order by k) = 1)", what: alone, at: "row",
			rewrite: "select k, row_number() over (order by k) from c", misused: "1/1: misuse of window function row_number()"},
		{refused: "select k from p order by row_number() over (order by n, k)",
			what: "window function in ORDER BY; select it with an alias, and order by the alias", at: "row",
			rewrite: "select k, row_number() over (order by n, k) as rn from p order by rn", apply: withoutLast},
		{refused: "select k from p order by count(*) over (), k", what: counted, at: "count",
			rewrite: "select k from p order by k"},
		{refused: "select k from p order by count(*) over () limit 2", what: counted, at: "count",
			rewrite: "select k from p order by k limit 2"},
		{refused: "select g from p group by g order by count(*) over () limit 3", what: counted, at: "count",
			rewrite: "select g from p group by g order by g limit 3"},
		{refused: "select k, row_number() over (order by 1) from p where k = 3",
			what: "constant as the ORDER BY of a window; write the columns of the primary key in its place", at: "1)",
			rewrite: "select k, row_number() over (order by k) from p where k = 3"},
		{refused: "select k, count() over () from p order by k", what: "count without *; write count(*) over ()", at: ") over",
			rewrite: "select k, count(*) over () from p order by k"},
		{refused: "select k, json_group_array(k) over () from p where k = 3", what: other, at: "json",
			rewrite: "select k from p where k = 3", apply: func(rows []string) []string {
				all := fmt.Sprintf("%q", "["+strings.Join(rows, ",")+"]")
				return each(func(_ int, row []string) []string { return append(row, all) })(rows)
			}},
		{refused: "select g, count(*), sum(count(*)) over () from p group by g order by g",
			what: "aggregate over a window with GROUP BY; compute the value in the application, from the groups that come back", at: "sum",
			rewrite: "select g, count(*) from p group by g order by g", apply: func(rows []string) []string {
				sum := 0
				each(func(_ int, row []string) []string { sum += number(row[1]); return row })(rows)
				return each(func(_ int, row []string) []string { return append(row, fmt.Sprint(sum)) })(rows)
			}},
		{refused: "select g, count(*), sum(count(*)) over () from p group by g order by g limit 1",
			what: "aggregate over a window with GROUP BY; leave out LIMIT, and compute the value and limit the groups in the application", at: "sum",
			rewrite: "select g, count(*) from p group by g order by g", apply: func(rows []string) []string {
				sum := 0
				each(func(_ int, row []string) []string { sum += number(row[1]); return row })(rows)
				return []string{rows[0] + "," + fmt.Sprint(sum)}
			}},
		{refused: "select g, count(*) over (order by g) from p group by g order by g",
			what: "aggregate over a window with GROUP BY; compute the value in the application, from the groups that come back", at: "count",
			rewrite: "select g from p group by g order by g", apply: each(func(i int, row []string) []string { return append(row, fmt.Sprint(i+1)) })},
		{refused: "select k, n, sum(n) over (order by k) from p where n is not null order by k desc limit 1",
			what: "window function other than row_number and count(*) over (); leave out LIMIT, select the rows with the terms of the window in ORDER BY, and compute the value and limit the rows in the application", at: "sum",
			rewrite: "select k, n from p where n is not null order by k", apply: func(rows []string) []string {
				sum := 0
				for _, row := range rows {
					_, n, _ := strings.Cut(row, ",")
					sum += number(n)
				}
				return []string{rows[len(rows)-1] + "," + fmt.Sprint(sum)}
			}},
		{refused: "select k, count(*) filter (where k = 1) over (order by k rows current row) from p order by k", what: other, at: "count",
			rewrite: "select k from p order by k", apply: each(func(_ int, row []string) []string {
				if row[0] == "1" {
					return append(row, "1")
				}
				return append(row, "0")
			})},
		{refused: "select k, count(*) over w from p where k = 1 window w as ()", what: "named window; write its PARTITION BY, ORDER BY, and frame in the parentheses of OVER", at: "count",
			rewrite: "select k, count(*) over () from p where k = 1"},
		{refused: "select max(k), count(*) over (partition by g) from p", what: oneRow, at: "count",
			rewrite: "select max(k) from p", apply: each(func(_ int, row []string) []string { return append(row, "1") })},
		{refused: "select max(k), sum(n) over () from p", what: "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application", at: "sum",
			rewrite: "select k, n from p order by k desc limit 1"},
		{refused: "select max(k), ntile(2) over () from p", what: oneRow, at: "ntile",
			rewrite: "select max(k) from p", apply: each(func(_ int, row []string) []string { return append(row, "1") })},
		{refused: "select sum(n) over (order by max(k)) from p", what: "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application", at: "sum",
			rewrite: "select n from p order by k desc limit 1"},
		{refused: "select sum(n) over (order by min(r)) from p", what: "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application", at: "sum",
			rewrite: "select n, r is null as z from p order by z, r, k limit 1", apply: withoutLast},
		{refused: "select 42, sum(max(k)) over () from p", what: "window function over an aggregate without GROUP BY; select the aggregate, and for min or max a column of its row with LIMIT 1 and ORDER BY x DESC for max(x), or, with x IS NULL in the list under an alias that is no column, ORDER BY the alias, x for min(x), then the primary key, which picks one of the rows that tie, and where no row stands for NULL, each in a statement of its own, in the same transaction, and compute the value and apply a LIMIT in the application", at: "sum",
			rewrite: "select 42, max(k) from p"},
		{refused: "select count(*) over (), k, max(n) from p", what: beside, at: "max",
			rewrite: "select k, n from p order by n desc, k limit 1", apply: each(func(_ int, row []string) []string { return append([]string{"1"}, row...) })},
		{refused: "select max(k), count(*) over () from p limit 1", what: oneRow, at: "count",
			rewrite: "select max(k) from p", apply: each(func(_ int, row []string) []string { return append(row, "1") })},
		{refused: "select max(k) from p order by row_number() over (order by k)", what: oneRow, at: "row",
			rewrite: "select max(k) from p"},
		{refused: "select max(k) from p order by sum(max(k)) over ()", what: oneRow, at: "sum",
			rewrite: "select max(k) from p"},
		{refused: "select max(k), count(*) over () from p union all select k, p from c order by 1, 2", what: oneRow, at: "count",
			rewrite: "select max(k), 1 from p union all select k, p from c order by 1, 2"},
		{refused: "select m + n from (select max(k) as m, count(*) over () as n from p)", what: oneRow, at: "count",
			rewrite: "select m + n from (select max(k) as m, 1 as n from p)"},
		{refused: "select distinct count(*) over (), max(k) from p union select 1, 2 order by 1, 2", what: oneRowTwice, at: "distinct",
			rewrite: "select 1, max(k) from p union select 1, 2 order by 1, 2"},
		{refused: "select k, count(*) over () as c from p union all select k, p from c order by c + 1, k", what: armed, at: "c + 1",
			rewrite: "select k, c, c + 1 as d from (select k, count(*) over () as c from p union all select k, p from c) order by d, k", misused: "1/1: 1st ORDER BY term does not match any column in the result set"},
		{refused: "select k, count(*) over () from p union all select k, p from c order by count(*) over (), k", what: armed, at: "count",
			rewrite: "select k, count(*) over () from p union all select k, p from c order by 2, k", misused: "1/1: 1st ORDER BY term does not match any column in the result set"},
		{refused: "select distinct count(*) over (), max(k) from p limit 0", what: oneRowTwice, at: "distinct",
			rewrite: "select max(k) from p", apply: func([]string) []string { return nil }},
		{refused: "select distinct count(*) over (), max(k) from p", what: oneRowTwice, at: "distinct",
			rewrite: "select max(k) from p", apply: each(func(_ int, row []string) []string { return append([]string{"1"}, row...) })},
		{refused: "select g, row_number() over (order by count(*), g) from p group by g order by g limit 2", what: grouped, at: "row",
			rewrite: "select g, row_number() over (order by c, g) from (select g, count(*) as c from p group by g) order by g limit 2"},
		{refused: "select count(*) over (), k, max(n) from p where k = 4", what: beside, at: "max",
			rewrite: "select k, n from p where k = 4 order by n desc, k limit 1", apply: each(func(_ int, row []string) []string { return append([]string{"1"}, row...) })},
		{refused: "select g, row_number() over (order by g) - 1 from p group by g order by g limit 2", what: numbered, at: "row",
			rewrite: "select g, rn - 1 from (select g, row_number() over (order by g) as rn from (select g from p group by g)) order by g limit 2"},
		{refused: "select g from p group by g having row_number() over (order by count(*) desc, g) = 1", what: numbered, at: "row",
			rewrite: "select g from (select g, row_number() over (order by c desc, g) as rn from (select g, count(*) as c from p group by g)) where rn = 1", misused: "1/1: misuse of window function row_number()"},
		{refused: "select g from p group by g order by 0 - row_number() over (order by g) limit 2", what: numbered, at: "0 -",
			rewrite: "select g, 0 - rn as x from (select g, row_number() over (order by g) as rn from (select g from p group by g)) order by x, g limit 2", apply: withoutLast},
		{refused: "select max(k), count(*) over () + 1 from p", what: one, at: "count",
			rewrite: "select max(k), 1 + 1 from p"},
		{refused: "select k, row_number() over (order by n, k) * 10 from p order by n, k limit 4", what: operand, at: "row",
			rewrite: "select k, rn * 10 from (select k, n, row_number() over (order by n, k) as rn from p) order by n, k limit 4"},
		{refused: "select distinct row_number() over (partition by g order by k) * 2 as x from p order by x limit 2", what: "window function in an expression; " + apart + "compute the expression, with those clauses, in a SELECT around it, whose ORDER BY has its whole list if it has a LIMIT", at: "row",
			rewrite: "select distinct rn * 2 as x from (select k, row_number() over (partition by g order by k) as rn from p) order by x limit 2"},
		{refused: "select distinct g from p order by 0 - row_number() over (order by k)", what: byNumber, at: "0 - row",
			rewrite: "select g, 0 - rn as x from (select g, k, row_number() over (order by k) as rn, row_number() over (partition by g order by k) as first from p) where first = 1 order by x, k", apply: withoutLast},
		{refused: "select distinct g from p order by row_number() over (order by k desc) limit 2", what: byNumber, at: "row",
			rewrite: "select g from (select g, k, row_number() over (order by k desc) as rn, row_number() over (partition by g order by k desc) as first from p) where first = 1 order by rn, k limit 2"},
		{refused: "select distinct g from p order by row_number() over (order by n, k)", what: byNumber, at: "row",
			rewrite: "select g from (select g, k, row_number() over (order by n, k) as rn, row_number() over (partition by g order by n, k) as first from p) where first = 1 order by rn, k"},
		{refused: "select distinct g, n from p order by row_number() over (partition by g order by n desc, k), g limit 3", what: byNumber, at: "row",
			rewrite: "select g, n from (select g, n, k, row_number() over (partition by g order by n desc, k) as rn, row_number() over (partition by g, n order by g, n desc, k) as first from p) where first = 1 order by rn, g, k limit 3"},
		{refused: "select distinct g from p order by row_number() over (partition by n order by k desc), g limit 2", what: byNumber, at: "row",
			rewrite: "select g from (select g, k, row_number() over (partition by n order by k desc) as rn, row_number() over (partition by g order by n, k desc) as first from p) where first = 1 order by rn, g, k limit 2"},
		{refused: "select distinct g from p order by row_number() over (order by k) - row_number() over (order by k desc), g limit 2", what: byNumber, at: "row_number() over (order by k) -",
			rewrite: "select g, a - b as x from (select g, k, row_number() over (order by k) as a, row_number() over (order by k desc) as b, row_number() over (partition by g order by k) as first from p) where first = 1 order by x, g, k limit 2", apply: withoutLast},
		{refused: "select distinct k from p order by count(*) over () - k limit 3", what: byNumber, at: "count",
			rewrite: "select k, total - k as x from (select k, count(*) over () as total, row_number() over (partition by k order by k) as first from p) where first = 1 order by x, k limit 3", apply: withoutLast},
		{refused: "select distinct g, count(*) from p group by g order by row_number() over (order by count(*) desc, g) limit 2", what: byNumber, at: "row",
			rewrite: "select g, c from (select g, c, row_number() over (order by c desc, g) as rn, row_number() over (partition by g, c order by c desc, g) as first from (select g, count(*) as c from p group by g)) where first = 1 order by rn, g limit 2"},
		{refused: "select distinct row_number() over (partition by g order by n) as rn from p group by g, n order by rn", what: "DISTINCT with row_number and GROUP BY; put the groups in a subquery in FROM, number them in a SELECT around it, which is in a subquery in FROM too, and write DISTINCT, ORDER BY, and LIMIT in a SELECT around that, whose ORDER BY has its whole list if it has a LIMIT", at: "distinct",
			rewrite: "select distinct rn from (select row_number() over (partition by g order by n) as rn from (select g, n from p group by g, n)) order by rn"},
		{refused: "select k from p where exists (select count(*) over (), max(k) from c where k > 99) order by k", what: "window function in the list of EXISTS; write 1 = 1 in place of the EXISTS, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery", at: "count",
			rewrite: "select k from p where 1 = 1 order by k"},
		{refused: "select row_number() over (order by count(*)) + 1 from p where k > 99",
			what: "aggregate in a window; write 1 in place of the window function, and select the aggregate as a column of its own, since there is one row, and apply a LIMIT in the application", at: "row",
			rewrite: "select 1 + 1, count(*) from p where k > 99", apply: withoutLast},
		{refused: "update p set n = case when count(*) over () = 1 then 1 end", what: alone, at: "count",
			rewrite: "select k, count(*) over () from p", misused: "1/1: misuse of window function count()"},
		{refused: "select k from p where n = (select k from c order by row_number() over (order by v desc, k) limit 1) order by k",
			what: "window function in a subquery; read the value in a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, where a SELECT around a subquery in FROM reads the window function, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", at: "row",
			rewrite: "select k from (select k, row_number() over (order by v desc, k) as rn from c) order by rn, k limit 1", apply: func(rows []string) []string {
				return follow("select k from p where n = ? order by k", int64(number(rows[0]))).rows
			}},
		{refused: "select distinct count(*) over () from p", what: distinct, at: "distinct",
			rewrite: "select distinct total from (select count(*) over () as total from p)"},
		{refused: "select distinct count(*) over () from p limit 1", what: distinct, at: "distinct",
			rewrite: "select distinct total from (select count(*) over () as total from p) order by total limit 1"},
		{refused: "select distinct count(*) over () from p limit 0", what: distinct, at: "distinct",
			rewrite: "select distinct total from (select count(*) over () as total from p) order by total limit 0"},
		{refused: "select distinct count(*) over () from p where k > 99", what: distinct, at: "distinct",
			rewrite: "select distinct total from (select count(*) over () as total from p where k > 99)"},
		{refused: "select row_number() over (order by count(*)) from p",
			what: "aggregate in a window; write 1 in place of the window function, and select the aggregate as a column of its own, since there is one row, and apply a LIMIT in the application", at: "row",
			rewrite: "select 1, count(*) from p", apply: withoutLast},
		{refused: "select distinct g, count(*) over () from p group by g order by g", what: "DISTINCT with GROUP BY; leave out DISTINCT", at: "distinct",
			rewrite: "select g, count(*) over () from p group by g order by g"},
		{refused: "select distinct row_number() over (order by k) > 2 from p", what: strings.Replace(operand, "ends with that key", "has its whole list", 1), at: "row",
			rewrite: "select distinct rn > 2 as x from (select row_number() over (order by k) as rn from p) order by x"},
		{refused: "select k, count(*) over () as total from p order by total, k", what: counted, at: "total,",
			rewrite: "select k, count(*) over () as total from p order by k"},
		{refused: "select k, count(*) over () as total from p order by total limit 2", what: counted, at: "total limit",
			rewrite: "select k, count(*) over () as total from p order by k limit 2"},
		{refused: "select k, row_number() over (order by k) as rn from p order by 0 - rn limit 3", what: aliased, at: "0 - rn",
			rewrite: "select k, rn, 0 - rn as x from (select k, row_number() over (order by k) as rn from p) order by x, k limit 3", apply: withoutLast},
		{refused: "select k, row_number() over (order by k) as n from p order by coalesce(n, 0) desc, k limit 3", what: aliased, at: "coalesce",
			rewrite: "select k, row_number() over (order by k) as rn, coalesce(n, 0) as x from p order by x desc, k limit 3", apply: withoutLast},
		{refused: "select g, count(*) over () as z from p group by g order by max(k) * z, g", what: aliased, at: "max",
			rewrite: "select g, z, m * z as x from (select g, count(*) over () as z, max(k) as m from p group by g) order by x, g", apply: withoutLast},
		{refused: "select g as x, count(*) over () as z from p group by x order by z + 1, x", what: aliased, at: "z + 1",
			rewrite: "select x, z, z + 1 as y from (select g as x, count(*) over () as z from p group by g) order by y, x", apply: withoutLast},
		{refused: "select *, count(*) over () as total from p order by total, k", what: counted, at: "total,",
			rewrite: "select *, count(*) over () as total from p order by k"},
		{refused: "select c.*, count(*) over () from p join c on c.p = p.k order by 4, c.k", what: counted, at: "4,",
			rewrite: "select c.*, count(*) over () from p join c on c.p = p.k order by c.k"},
		{refused: "select k, row_number() over (order by k) as rn from p order by 0 - row_number() over (order by k) limit 3", what: larger, at: "0 - row",
			rewrite: "select k, rn, 0 - rn as x from (select k, row_number() over (order by k) as rn from p) order by x, k limit 3", apply: withoutLast},
		{refused: "select k from p order by g desc, 0 - row_number() over (order by k) limit 4", what: larger, at: "0 - row",
			rewrite: "select k, 0 - rn as x from (select k, g, row_number() over (order by k) as rn from p) order by g desc, x, k limit 4", apply: withoutLast},
		{refused: "select g, count(*) over () from p group by g, 2 order by g",
			what: "window function in GROUP BY; leave out the term, since a window function sees the groups", at: "2 order",
			rewrite: "select g, count(*) over () from p group by g order by g", misused: "1/1: misuse of window function count()"},
		{refused: "select max(k), count(*) over () from p",
			what: oneRow, at: "count",
			rewrite: "select max(k) from p", apply: each(func(_ int, row []string) []string { return append(row, "1") })},
		{refused: "select g, row_number() over (order by g desc) from p group by g order by g desc", what: grouped, at: "row",
			rewrite: "select g, row_number() over (order by g desc) from (select g from p group by g) order by g desc"},
		{refused: "select distinct g, count(*) over () from p order by g", what: distinct, at: "distinct",
			rewrite: "select distinct g, total from (select g, count(*) over () as total from p) order by g"},
		{refused: "select distinct g, row_number() over (order by k) as rn from p order by rn",
			what: "DISTINCT with row_number; leave out DISTINCT, since no two rows have the same number", at: "distinct",
			rewrite: "select g, row_number() over (order by k) as rn from p order by rn"},
		{refused: "select distinct row_number() over (partition by g order by k) as rn from p order by rn", what: distinct, at: "distinct",
			rewrite: "select distinct rn from (select row_number() over (partition by g order by k) as rn from p) order by rn"},
		{refused: "select distinct row_number() over (partition by g order by k) as rn from p order by rn limit 2", what: distinct, at: "distinct",
			rewrite: "select distinct rn from (select row_number() over (partition by g order by k) as rn from p) order by rn limit 2"},
		{refused: "select 7, count(*) over ()", what: "window function without FROM; write 1 in place of it", at: "count", rewrite: "select 7, 1"},
		{refused: "select k from p where k = (select row_number() over (order by k desc) from c order by k limit 1)",
			what: "window function in a subquery; read the value in a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, and bind it, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", at: "row",
			rewrite: "select row_number() over (order by k desc) from c order by k limit 1", apply: func(rows []string) []string {
				return follow("select k from p where k = ?", int64(number(rows[0]))).rows
			}},
		{refused: "select k from p where exists (select count(*) over () from c) order by k", what: "window function in the list of EXISTS; write 1 in place of it, since the list is not computed, and leave out any LIMIT", at: "count",
			rewrite: "select k from p where exists (select 1 from c) order by k"},
		{refused: "select k from p where exists (select count(*) over () from c where c.p = p.k) order by k", what: "window function in the list of EXISTS; write 1 in place of it, since the list is not computed, and leave out any LIMIT", at: "count",
			rewrite: "select k from p where exists (select 1 from c where c.p = p.k) order by k"},
		{refused: "select k from p where not exists (select count(*) over () from c where k > 99) order by k", what: "window function in the list of EXISTS; write 1 in place of it, since the list is not computed, and leave out any LIMIT", at: "count",
			rewrite: "select k from p where not exists (select 1 from c where k > 99) order by k"},
		{refused: "select k from p where not exists (select g, count(*) over () from p group by g having count(*) > 1 limit 0) order by k", what: "NOT operator; " + decide + "write ? = 0" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "not",
			rewrite: "select g, count(*) over () from p group by g having count(*) > 1", apply: func(rows []string) []string {
				return follow("select k from p where ? = 0 order by k", int64(min(len(rows), 0))).rows
			}},
		{refused: "select k from p where not exists (select count(*) over () from c where k > 99 limit 1) order by k", what: "window function in the list of EXISTS; write 1 in place of it, since the list is not computed, and leave out any LIMIT", at: "count",
			rewrite: "select k from p where not exists (select 1 from c where k > 99) order by k"},
		{refused: "select k from p where not exists (select max(k) from c where k > 99) order by k", what: "NOT operator; write 1 = 0 in its place, since an aggregate without GROUP BY always gives a row, unless the argument of an aggregate has only columns of the statement around the subquery", at: "not",
			rewrite: "select k from p where 1 = 0 order by k"},
		{refused: "select k from p where not exists (select max(k) from c having max(k) > 99) order by k", what: "NOT operator; " + decide + "write ? = 0" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "not",
			rewrite: "select max(k) from c having max(k) > 99", apply: func(rows []string) []string {
				return follow("select k from p where ? = 0 order by k", int64(min(len(rows), 1))).rows
			}},
		{refused: "select k from p where exists (select count(*) over () from c order by k limit 1 offset 9) order by k", what: "window function in the list of EXISTS; " + decide + "write ? = 1" + gives, at: "count",
			rewrite: "select count(*) over () from c order by k", apply: func(rows []string) []string {
				return follow("select k from p where ? = 1 order by k", int64(min(max(len(rows)-9, 0), 1))).rows
			}},
		{refused: "select k from p where exists (select count(*) over () from c where c.p = p.k limit 1 offset 1) order by k", what: "window function in the list of EXISTS; " + decide + "write ? = 1" + gives, at: "count",
			rewrite: "select k from p order by k", apply: func(keys []string) []string {
				return follow("select k from p where k in (" + meeting(keys, "select count(*) over () from c where c.p = ?", 1) + ") order by k").rows
			}},
		{refused: "select k from p where exists (select count(*) over (), max(k) from c where c.p = p.k having max(k) > 3) order by k", what: "window function in the list of EXISTS; " + decide + "write ? = 1" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "count",
			rewrite: "select k from p order by k", apply: func(keys []string) []string {
				return follow("select k from p where k in (" + meeting(keys, "select max(k) from c where c.p = ? having max(k) > 3", 0) + ") order by k").rows
			}},
		{refused: "select k from p where exists (select count(*) over () from c where c.p = p.k group by v having count(*) > 1) order by k",
			what: grouping + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "count(*) over",
			rewrite: "select k from p order by k", apply: func(keys []string) []string {
				return follow("select k from p where k in (" + meeting(keys, "select count(*) over () from c where c.p = ? group by v having count(*) > 1", 0) + ") order by k").rows
			}},
		{refused: "select k, count(*) over () from p where exists (select count(*) over () from c where c.p = p.k limit 1 offset 1) order by k", what: "window function in the list of EXISTS; " + decide + "write ? = 1" + gives, at: "count",
			rewrite: "select k from p order by k", apply: func(keys []string) []string {
				return follow("select k, count(*) over () from p where k in (" + meeting(keys, "select count(*) over () from c where c.p = ?", 1) + ") order by k").rows
			}},
		{refused: "select k from p where exists (select row_number() over (order by v) from c group by v having count(*) > 1) order by k", what: grouping + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "row",
			rewrite: "select k from p where (select count(*) from c group by v having count(*) > 1 order by v limit 1) is not null order by k"},
		{refused: "select distinct n, row_number() over (partition by g order by k) as rn from p order by row_number() over (order by r, k)", what: byNumber + "; compute a window function of the list in a subquery inside it, whose window is then the first", at: "distinct",
			rewrite: "select n, rn from (select n, rn, g, k, row_number() over (order by r, k) as x, row_number() over (partition by n, rn order by g, k) as first from (select n, g, r, k, row_number() over (partition by g order by k) as rn from p)) where first = 1 order by x, g, k"},
		{refused: "select distinct n from p order by row_number() over (partition by g order by n desc, k) limit 2", what: byNumber, at: "row",
			rewrite: "select n from (select n, g, k, row_number() over (partition by g order by n desc, k) as rn, row_number() over (partition by n order by g, n desc, k) as first from p) where first = 1 order by rn, g, n desc, k limit 2"},
		{refused: "select k from p where not exists (select distinct v from c limit 1 offset 4) order by k", what: "NOT operator; " + decide + "write ? = 0" + gives, at: "not",
			rewrite: "select distinct v from c", apply: func(rows []string) []string {
				return follow("select k from p where ? = 0 order by k", int64(min(max(len(rows)-4, 0), 1))).rows
			}},
		{refused: "select k from p where exists (select count(*) over (), max(k) from c except select 1, 6) order by k", what: "window function in the list of EXISTS; " + decide + "write ? = 1" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "count",
			rewrite: "select max(k) from c", apply: func(rows []string) []string {
				// Of the rows 1, 6 and 1, 6 the EXCEPT leaves none.
				left := slices.DeleteFunc(slices.Clone(rows), func(max string) bool { return "1,"+max == follow("select 1, 6").rows[0] })
				return follow("select k from p where ? = 1 order by k", int64(len(left))).rows
			}},
		{refused: "select k from p where not exists (select max(k) from c having max(k) > 1) order by k", what: "NOT operator; " + decide + "write ? = 0" + gives + ", unless the argument of an aggregate has only columns of the statement around the subquery", at: "not",
			rewrite: "select max(k) from c having max(k) > 1", apply: func(rows []string) []string {
				return follow("select k from p where ? = 0 order by k", int64(min(len(rows), 1))).rows
			}},
		{refused: "select k from p where not exists (select g, count(*) over () from p group by g having count(*) > 9) order by k", what: "NOT operator; write (SELECT count(*) FROM ... GROUP BY g HAVING ... ORDER BY g LIMIT 1) IS NULL, unless the argument of an aggregate has only columns of the statement around the subquery", at: "not",
			rewrite: "select k from p where (select count(*) from p group by g having count(*) > 9 order by g limit 1) is null order by k"},
		{refused: "select k from p where k in (select row_number() over (order by k desc) from c) order by k", what: "window function in a subquery of IN; first run the subquery as a statement of its own, with the primary key or the terms of GROUP BY at the end of its ORDER BY if it has a LIMIT, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", at: "row",
			rewrite: "select row_number() over (order by k desc) as rn from c order by rn", apply: func(rows []string) []string {
				return follow("select k from p where k in (" + strings.Join(rows, ", ") + ") order by k").rows
			}},
		{refused: "select k from p where k in (select k from (select k, row_number() over (partition by g order by k) as rn from p) where rn = 1) order by k", what: "subquery in FROM of a subquery; run the outer subquery in a statement of its own, and write its values in the list, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments", at: "(select k, row",
			rewrite: "select k from (select k, row_number() over (partition by g order by k) as rn from p) where rn = 1", apply: func(rows []string) []string {
				return follow("select k from p where k in (" + strings.Join(rows, ", ") + ") order by k").rows
			}},
		{refused: "select c, row_number() over (order by c) from (select g, count(*) as c from p group by g) where c > 2", what: "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; order its window by g too", at: "row",
			rewrite: "select c, row_number() over (order by c, g) from (select g, count(*) as c from p group by g) where c > 2"},
		{refused: "with r as (select count(*) as c from p group by g) select c, row_number() over (order by c) from r where c > 2", what: "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window; add g to its list, and order its window by it too", at: "row",
			rewrite: "with r as (select g, count(*) as c from p group by g) select c, row_number() over (order by c, g) from r where c > 2"},
		{refused: "select k, g from (select k, g, row_number() over (partition by g order by n desc, k) as rn from p) where rn = 1 order by g limit 2", what: "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; order by k too", at: "2",
			rewrite: "select k, g from (select k, g, row_number() over (partition by g order by n desc, k) as rn from p) where rn = 1 order by g, k limit 2"},
		{refused: "select lower(g) over () from p", what: "OVER after a function that is no window function; leave out OVER", at: "lower",
			rewrite: "select lower(g) from p", misused: "1/1: lower() may not be used as a window function"},
		{refused: "update p set n = 3 where k in (1, 2) returning count(*) over ()",
			what: "window function in RETURNING; leave it out, and count or number the rows that come back in the application", at: "count",
			rewrite: "update p set n = 3 where k in (1, 2) returning 2", misused: "1/1: misuse of window function count()"},
		{refused: "select row_number() from p",
			what: "row_number without OVER; write row_number() over (order by ...), with the columns of the primary key as the last terms", at: "row",
			rewrite: "select row_number() over (order by k) from p", misused: "1/1: misuse of window function row_number()"},
		{refused: "select row_number(distinct) over (order by k) from p", what: "DISTINCT in a call; leave out DISTINCT", at: "distinct",
			rewrite: "select row_number() over (order by k) from p", misused: "1/1: DISTINCT is not supported for window functions"},
		{refused: "select k, row_number() over (order by hex(randomblob(4)), k) from p",
			what: "randomblob in a window; select the value as a column, and number the rows in the application", at: "hex",
			rewrite: "select k, hex(randomblob(4)) from p", misused: "random"},
	} {
		t.Run(tc.refused, func(t *testing.T) {
			got := d.i.query(tc.refused)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", tc.what, strings.LastIndex(tc.refused, tc.at)), got.message)
			want := d.o.runAsWritten(t, tc.refused)
			if tc.misused != "random" {
				is.Equal(t, tc.misused, want.err)
			}
			for range 4 {
				rewritten := d.i.query(tc.rewrite)
				is.Equal(t, "", rewritten.err, rewritten.message)
				if tc.misused != "random" {
					is.Equal(t, d.o.runAsWritten(t, tc.rewrite).String(), rewritten.String())
				}
				if tc.misused != "" {
					continue
				}
				rows := rewritten.rows
				if tc.apply != nil {
					rows = tc.apply(rows)
				}
				is.EqualSlice(t, want.rows, rows)
			}
		})
	}
}

// answersDuo has the table t, whose v holds the smallest integer in the row 1, a zero in the row 2, and NULL in the
// row 4, and s a long text in the row 3.
func answersDuo(t *testing.T) *duo {
	t.Helper()
	return newDuo(t, 2000,
		"create table t (k int primary key, g int, v int, s text) strict, without rowid",
		"create table e (k int primary key, w int) strict, without rowid",
		"insert into t values (1, 1, -9223372036854775807 - 1, 'a'), (2, 1, 0, 'b'), (3, 2, 7, '"+strings.Repeat("z", 700)+"'), (4, null, null, null)",
		"insert into e values (1, 5), (2, 6), (3, null)")
}

func TestEngine_windowCarried(t *testing.T) {
	// bothAnswer requires of src what SQLite gives, in every direction, and that this is the error failure, or rows for "".
	bothAnswer := func(t *testing.T, d *duo, failure, src string, args ...any) {
		t.Helper()
		is.Equal(t, failure, d.o.runAsWritten(t, src, args...).err, src)
		d.draws(false, src, args...)
	}

	t.Run("should fail as SQLite does with a column of a body that the list names beside a window function, for a row where the expression around it does not read it", func(t *testing.T) {
		d := answersDuo(t)
		const overflow, big = "1/1: integer overflow", "18/18: string or blob too big"
		for _, tc := range []struct{ failure, src string }{
			{overflow, "with x as (select k, abs(v) as a from t) select coalesce(k, a), count(*) over () from x"},
			{overflow, "select case when k > 1 then a else 0 end, row_number() over (order by k) from (select k, abs(v) as a from t)"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, coalesce(k, a) as c, count(*) over () from x order by k desc limit 1"},
			{overflow, "with x as (select k, abs(v) as a from t) select a, count(*) over () from x order by k desc limit 1"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, count(*) over () from x order by a, k"},
			{overflow, "with x as (select k, abs(v) as a from t), y as (select k, coalesce(k, a) as b, count(*) over () as c from x) select k, c from y"},
			{overflow, "select coalesce(k, a), count(*) over () from (select t.k, abs(v) as a from t left join e on e.k = t.k) as x"},
			{overflow, "select 1, 2 from e where k = 0 union all select coalesce(k, a), count(*) over () from (select k, abs(v) as a from t) as x"},
			{big, "with x as (select k, s || s || s as a, s || s as b from t) select coalesce(k, length(a), length(b)), count(*) over () from x"},
			// A body is a table of a join, first or second, or both are.
			{overflow, "select x.k, coalesce(x.k, x.a), count(*) over () from (select k, abs(v) as a from t) as x join e on e.k = x.k order by x.k"},
			{overflow, "select e.k, coalesce(e.k, x.a), count(*) over () from e join (select k, abs(v) as a from t) as x on e.k = x.k order by e.k"},
			{overflow, "with x as (select k, abs(v) as a from t), y as (select k, w + 1 as b from e) select x.k, coalesce(x.k, y.b, x.a), count(*) over () from x join y on x.k = y.k order by x.k"},
			{overflow, "with x as (select k, w + 1 as b from e), y as (select k, abs(v) as a from t) select x.k, coalesce(x.k, y.a, x.b), count(*) over () from x join y on x.k = y.k order by x.k"},
			{"", "select x.k, count(*) over () from (select k, abs(v) as a from t) as x join e on e.k = x.k order by x.k"},
			{"", "select x.k, coalesce(x.k, x.a) from (select k, abs(v) as a from t) as x join e on e.k = x.k order by x.k"},
			// Nothing names it, a window alone does, or no row has it.
			{"", "with x as (select k, abs(v) as a from t) select k, count(*) over () from x"},
			{"", "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by k) from x"},
			// SQLite computes the terms of each window but the innermost for the select within it. The first of the
			// text is the outermost, and an ORDER BY that names it has a copy of it further in.
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by k), count(*) over () from x"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (order by coalesce(k, a), k), row_number() over (order by k) from x"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by k) as n, count(*) over (), row_number() over (partition by coalesce(k, a) order by k) from x"},
			{"", "with x as (select k, abs(v) as a from t) select k, count(*) over (), row_number() over (partition by coalesce(k, a) order by k) from x"},
			{"", "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by k), row_number() over (partition by coalesce(k, a) order by k) from x"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by k) as n from x order by n, k"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by k) as n from x order by k, 2 limit 1"},
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (order by k) as m, row_number() over (partition by coalesce(k, a) order by k) from x order by m"},
			{"", "with x as (select k, abs(v) as a from t) select k, row_number() over (order by k), row_number() over (partition by coalesce(k, a) order by k) as n from x order by n, k"},
			{"", "with x as (select k, abs(v) as a from t) select k, count(*) over (), row_number() over (partition by coalesce(k, a) order by k) as n from x order by n, k"},
			{"", "with x as (select k, abs(v) as a from t) select coalesce(k, a), count(*) over () from x where k > 1"},
			// SQLite compares the type of a CAST with the case and the spelling of its letters, so these are two windows.
			{overflow, "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by cast(k as int), k), row_number() over (partition by coalesce(k, a) order by cast(k as integer), k) from x"},
			{"", "with x as (select k, abs(v) as a from t) select k, row_number() over (partition by coalesce(k, a) order by cast(k as int), k), row_number() over (partition by coalesce(k, a) order by cast(k as int), k) from x"},
			// It names a column of its own body, whose expression reads the failing one for no row.
			{"", "with x as (select k, abs(v) as a from t), y as (select k, coalesce(k, a) as b from x) select b, count(*) over () from y"},
			// Without a window function, the expression decides.
			{"", "with x as (select k, abs(v) as a from t) select coalesce(k, a) from x"},
			{"", "with x as (select k, abs(v) as a from t) select k, coalesce(k, a) from x order by k limit 2"},
		} {
			bothAnswer(t, d, tc.failure, tc.src)
		}
	})

	t.Run("should fail as SQLite does for the row that stands for a group", func(t *testing.T) {
		d := answersDuo(t)
		const overflow = "1/1: integer overflow"
		for _, tc := range []struct{ failure, src string }{
			{overflow, "with x as (select k, abs(v) as a from t) select coalesce(k, a), min(k), count(*) over () from x group by 1"},
			{overflow, "with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, min(k), count(*) over () from x group by c order by c desc"},
			{"", "with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, max(k), count(*) over () from x group by c"},
			{"", "with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, min(k), count(*) over () from x group by c having max(k) > 2"},
			{"", "with x as (select k, g, abs(v) as a from t where k > 1) select coalesce(g, a) as c, min(k), count(*) over () from x group by c"},
			{overflow, "with x as (select k, g, abs(v) as a from t) select coalesce(x.g, x.a) as c, min(x.k), count(*) over () from x join e on e.k = x.k group by c"},
			{"", "with x as (select k, g, abs(v) as a from t) select coalesce(x.g, x.a) as c, max(e.k), count(*) over () from x join e on e.k = x.k group by c"},
			// The ORDER BY names it too, and a GROUP BY alone does not.
			{overflow, "with x as (select k, g, abs(v) as a from t) select g, count(*) over () from x group by g, coalesce(k, a) order by g, coalesce(k, a)"},
			{"", "with x as (select k, g, abs(v) as a from t) select g, count(*) over () from x group by g, coalesce(k, a) order by g"},
			{"", "with x as (select k, g, abs(v) as a from t) select coalesce(g, 0) as c, sum(coalesce(k, a)), count(*) over () from x group by c"},
			{"", "with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, min(k) from x group by c"},
			// The last min or max that SQLite has not seen before decides. A value that the text writes out is not that
			// of a body with the same text, but two names of one value are one.
			{overflow, "with x as (select k, g, abs(v) as a, k + 1 as b from t) select coalesce(g, a) as c, min(k + 1), max(k), min(b), count(*) over () from x group by c"},
			{"", "with x as (select k, g, abs(v) as a, k + 1 as b from t) select coalesce(g, a) as c, min(b), max(k), min(b), count(*) over () from x group by c"},
			{"", "with x as (select k, g, abs(v) as a, k + 1 as b, k + 1 as d from t) select coalesce(g, a) as c, min(d), max(k), min(b), count(*) over () from x group by c"},
			{"", "with x as (select k, g, abs(v) as a, k as b from t) select coalesce(g, a) as c, min(k), max(k), min(b), count(*) over () from x group by c"},
			// Two terms of the ORDER BY with one value are two calls too, and LIKE has its pattern looked at first.
			{overflow, "with x as (select k, g, abs(v) as a, k + 1 as b from t) select coalesce(g, a) as c, min(k + 1), max(k), count(*) over () from x group by c order by min(k + 1), min(b)"},
			{overflow, "with x as (select k, g, abs(v) as a, k as b from t) select coalesce(g, a) as c, min(k) like max(k), min(b), count(*) over () from x group by c"},
			// SQLite writes a body with a constant or a test into the select around it too, which s4ql runs by itself.
			{overflow, "with x as (select k, g, v, 7 as b, 7 as d from t), y as (select k, g, abs(v) as a, k + b as b, k + d as d from x) select coalesce(g, a) as c, max(b), min(k), max(d), count(*) over () from y group by c"},
			{overflow, "with x as (select k, g, v, 7 as z, k as b from t), y as (select k, g, abs(v) as a, z + 1 as z, b from x) select coalesce(g, a) as c, max(b), min(k + 1), max(k), count(*) over () from y group by c"},
			{overflow, "with x as (select k, g, v, g is null as n, k as b from t), y as (select k, g, abs(v) as a, n, b from x where n = 0) select coalesce(g, a) as c, max(b), min(k + 1), max(k), count(*) over () from y group by c"},
			{overflow, "with x as (select k, g, v, 0 as b, -0 as d from t), y as (select k, g, abs(v) as a, k + b as b, k + d as d from x) select coalesce(g, a) as c, min(b), max(k), min(d), count(*) over () from y group by c"},
			{"", "with x as (select k, g, v, 0 as b, 0 as d from t), y as (select k, g, abs(v) as a, k + b as b, k + d as d from x) select coalesce(g, a) as c, max(k), min(b), max(k), min(d), max(k + 0), count(*) over () from y group by c"},
			// Two subqueries are never one expression.
			{overflow, "with x as (select k, g, v, k as p, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b, p + n as d from x) select coalesce(g, a) as c, min(b), max(k), min(d), count(*) over () from y group by c"},
			{overflow, "with x as (select k, g, v, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b from x) select coalesce(g, a) as c, min(b), max(k), min(b), count(*) over () from y group by c"},
			{overflow, "with x as (select k, g, v, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b from x) select coalesce(g, a) as c, min(b), max(k), count(*) over () from y group by c having min(b) > 0"},
			{"", "with x as (select k, g, v, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b from x) select coalesce(g, a) as c, max(b), min(k), max(b), count(*) over () from y group by c"},
			{overflow, "with x as (select k, g, v, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b from x) select coalesce(g, a) as c, min(b) as m, max(k), count(*) over () from y group by c order by 2"},
			{overflow, "with x as (select k, g, v, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b from x) select coalesce(g, a) as c, min(b) as m, max(k), count(*) over () from y group by c order by m"},
			{"", "with x as (select k, g, v, (select max(k) from t) as n from t), y as (select k, g, abs(v) as a, k + n as b from x) select coalesce(g, a) as c, min(b) as m, max(k), count(*) over () from y group by c order by c"},
			// The sign of a zero is that of the row, and the text names the table of one column alone.
			{"", "select x.v * 0.0 as a, x.v * 0.0 as b, max(k) from (select k, k * 2 - 3 as v from t order by k limit 2) as x group by x.v * 0.0"},
			{"", "select x.v * 0.0 as z, max(x.k), min(x.k), count(*) over () from (select k, k * 2 - 3 as v from t order by k limit 2) as x group by x.v * 0.0 having max(k) > 0"},
			{"", "select x.v * 0.0 as z, max(x.k), min(x.k), count(*) over () from (select k, k * 2 - 3 as v from t order by k limit 2) as x group by x.v * 0.0 order by max(k)"},
			// The ORDER BY has the deciding call as a second name of what it sorts by before.
			{overflow, "with x as (select k, g, v, k as p, g is null as n from t), y as (select k, p, g, abs(v) as a, k + 1 as b from x where n = 0) select coalesce(g, a) as c, min(k + 1), max(k), count(*) over () from y group by c having max(p) > 0 order by min(k + 1), min(b)"},
			// A column that nothing names has too many parts to be written out.
			{overflow, "with x as (select k, g, v, k+k+k+k+k+k+k+k as a from t), y as (select k, g, v, a+a+a+a+a+a+a+a as a from x), z as (select k, g, v, a+a+a+a+a+a+a+a as a from y), w as (select k, g, abs(v) as a, k as b from z) select coalesce(g, a) as c, max(b), min(k), max(k), count(*) over () from w group by c"},
			{overflow, "with x as (select k, g, v, k as p, k+k+k+k+k+k+k+k as a from t), y as (select k, g, v, p, a+a+a+a+a+a+a+a as a from x), z as (select k, g, v, p, a+a+a+a+a+a+a+a as a from y), w as (select k, g, abs(v) as a, p, a as b from z) select coalesce(g, a) as c, max(p), min(k), max(k), sum(b), count(*) over () from w group by c"},
			{"", "with x as (select distinct k, g, v, k as b from t), y as (select k, g, abs(v) as a, b from x) select coalesce(g, a) as c, max(b), min(k + 1), max(k), count(*) over () from y group by c"},
			{"", "with x as (select k, g, abs(v) as a, k as b from t) select coalesce(g, a) as c, max(k) like min(k), max(b), count(*) over () from x group by c"},
			{overflow, "with x as (select k, g, abs(v) as a, cast(k as int) as b, cast(k as integer) as d from t) select coalesce(g, a) as c, min(d), max(k), min(b), count(*) over () from x group by c"},
			{overflow, "with x as (select k, g, abs(v) as a, cast(k as int) as b from t) select coalesce(g, a) as c, min(cast(k as int)), max(k), min(b), count(*) over () from x group by c"},
		} {
			bothAnswer(t, d, tc.failure, tc.src)
		}
	})

	t.Run("should take the first row of a group in its own order, where SQLite reads by an index that has another one first", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int, v int) strict, without rowid", "create index t_gv on t (g, v)",
			"insert into t values (1, 1, 5), (2, 1, -9223372036854775807 - 1)")
		const src = "with x as (select k, g, abs(v) as a from t) select coalesce(g, a) as c, count(*) over () from x group by c"
		is.Equal(t, "1/1: integer overflow", d.o.runAsWritten(t, src).err)
		for seed := range uint64(6) {
			d.i.e.SetSeed(seed)
			is.EqualSlice(t, []string{"1,1"}, d.i.query(src).rows)
		}
		// A min or max decides on the row in both.
		bothAnswer(t, d, "", strings.Replace(src, "count(*)", "min(k), count(*)", 1))
		bothAnswer(t, d, "1/1: integer overflow", strings.Replace(src, "count(*)", "max(k), count(*)", 1))
	})

	t.Run("should count the bytes of each column of a body that the select names, also of two with one value", func(t *testing.T) {
		d := newDuo(t, 2000)
		d.run("create table u (k int primary key, s text) strict, without rowid").ok()
		d.run("insert into u values (1, replace('xxxxxxxxxxxxxxxxxxxx', 'x', 'zzzzzzzzzzzzzzzzzzzz'))").ok()
		for _, tc := range []struct{ list, body, tail string }{
			{"coalesce(k, length(a), length(b))", "s || s || s as a, s || s || s as b", ""},
			{"coalesce(k, length(a), length(b))", "s || s || s as a, s || s || s as b", " group by 1"},
			{"coalesce(k, length(a), length(b), length(c), length(d), length(e))", "s as a, s as b, s as c, s as d, s as e", ""},
			{"coalesce(k, length(a), length(b), length(c), length(d), length(e))", "s as a, s as b, s as c, s as d, s as e", " group by 1"},
			{"coalesce(k, length(a), length(b), length(c), length(d), length(e))", "s as a, s as b, s as c, s as d, s as e", " group by k, a, b, c, d, e"},
			{"k", "s || s || s as a, s || s || s as b", " order by a, b"},
			{"coalesce(k, length(a)), b", "s || s || s as a, '" + strings.Repeat("q", 1000) + "' as b", ""},
			{"coalesce(k, length(a), length(b))", "s || s || s as a, '" + strings.Repeat("q", 1000) + "' as b", " group by 1"},
		} {
			src := "select " + tc.list + ", count(*) over () from (select k, " + tc.body + " from u)" + tc.tail
			is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, src).err, src)
			got := d.i.query(src)
			is.True(t, got.err == "18/18: string or blob too big" || strings.Contains(got.message, "window function over a row over the length limit"), src+": "+got.message)
			// The first column of them alone fits.
			d.draws(false, "select coalesce(k, length(a), length(a)), count(*) over () from (select k, "+tc.body+" from u)")
		}
	})

	t.Run("should refuse to tell which of two calls decides on the row of a group where a value is too large to compare", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, g int, v int) strict, without rowid", "insert into t values (1, 1, 1), (2, 1, 2)")
		const large = "with x as (select k, g, v, k+k+k+k+k+k+k+k as a from t), y as (select k, g, v, a+a+a+a+a+a+a+a as a from x), z as (select k, g, v, a+a+a+a+a+a+a+a as a from y) "
		bothAnswer(t, d, "", large+"select coalesce(g, v) as c, max(a) from z group by c")
		bothAnswer(t, d, "", large+"select g, max(a), min(k), count(*) over () from z group by g")
		bothAnswer(t, d, "", large+"select g + 1, max(a), min(k) from z group by g + 1")
		for _, src := range []string{
			"select coalesce(g, v) as c, max(a), min(k), count(*) over () from (select k, g, abs(v) as v, a from z) group by c",
		} {
			is.Equal(t, "not supported", d.i.query(large+src).err, src)
		}
	})

	t.Run("should count both of two names of one value that the rows are sorted by", func(t *testing.T) {
		d := newDuo(t, 2000, "create table u (k int primary key, s text) strict, without rowid", "insert into u values (1, '"+strings.Repeat("z", 360)+"')")
		const src = "select a || a || a || a, count(*) over () from (select s as a, s as b from u) order by a"
		bothAnswer(t, d, "", src)
		is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, src+", b").err)
		is.Equal(t, "not supported", d.i.query(src+", b").err)
		for _, src := range []string{
			"select count(*) over () from (select k, substr(s, 1, 260) as a, substr(s, 1, 260) as b, substr(s, 1, 260) as c, substr(s, 1, 260) as d from u) group by k order by hex(max(a)), hex(max(b)), hex(max(c)), hex(max(d))",
			"select length(max(a)), count(*) over () from (select k, s || substr(s, 1, 180) as a, s || substr(s, 1, 180) as b, s || substr(s, 1, 180) as c, s || substr(s, 1, 180) as d from u) group by k order by length(max(b)), length(max(c)), length(max(d))",
		} {
			is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, src).err)
			is.Equal(t, "not supported", d.i.query(src).err, src)
		}
		// The groups come in the order of the sort.
		short := newDuo(t, 2000, "create table u (k int primary key, s text) strict, without rowid", "insert into u values (1, '"+strings.Repeat("z", 88)+"')")
		const grouped = "select hex(hex(hex(hex(a)))), count(*) over () from (select s as a, s as b from u) group by hex(hex(a)), hex(hex(b)) order by hex(hex(a))"
		bothAnswer(t, short, "", grouped)
		is.Equal(t, "18/18: string or blob too big", short.o.runAsWritten(t, grouped+", hex(hex(b))").err)
		is.Equal(t, "not supported", short.i.query(grouped+", hex(hex(b))").err)
		const three = "select s || s || s, count(*) over () from (select s, substr(s, 1, 330) as a, substr(s, 1, 330) as b, substr(s, 1, 330) as c from u) order by a, b, c"
		is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, three).err)
		is.Equal(t, "not supported", d.i.query(three).err)
	})

	t.Run("should give a row whose columns fit, also of one value twice or of a long constant", func(t *testing.T) {
		d := newDuo(t, 2000, "create table u (k int primary key, s text) strict, without rowid", "insert into u values (1, '"+strings.Repeat("z", 400)+"')")
		for _, src := range []string{
			"select a, b, count(*) over () from (select s || s as a, s || s as b from u)",
			"select k, a, b, count(*) over () from (select k, s as a, s as b from u)",
			"select a, b, count(*) over () from (select s as a, s as b from u) group by a, b",
			"select a, b, min(s || s), count(*) over () from (select k as a, k as b, s from u) group by a, b",
			"select k, lower(a), count(*) over () from (select k, s || s as a from u) order by k",
			"select s || s, count(*) over () from (select k as a, k as b, s from u) order by a, b, s",
			"select k, b, count(*) over () from (select k, '" + strings.Repeat("q", 1000) + "' as b from u)",
		} {
			bothAnswer(t, d, "", src)
		}
	})

	t.Run("should give its own error before the first row, for the first value that fails in the order of the text", func(t *testing.T) {
		d := answersDuo(t)
		for _, tc := range []struct{ src, message, at string }{
			{"with x as (select k, 6 / v as a, v - 1 as b from t) select coalesce(k, b), coalesce(k, a), count(*) over () from x", "integer overflow in -", "v - 1"},
			{"with x as (select k, 6 / v as a, v - 1 as b from t) select coalesce(k, a), coalesce(k, b), count(*) over () from x where k > 1", "division by zero in /", "6 / v"},
			{"with x as (select k, 6 / v as a, 9223372036854775807 + k as b from t) select coalesce(k, a), coalesce(k, b), count(*) over () from x where k = 2", "division by zero in /", "6 / v"},
			{"with x as (select k, 6 / v as a, 9223372036854775807 + k as b from t) select coalesce(k, b), coalesce(k, a), count(*) over () from x where k = 2", "integer overflow in +", "92"},
			{"with x as (select k, 6 / v as a, v - 1 as b from t) select k, coalesce(k, a), count(*) over () from x order by k desc limit 1", "division by zero in /", "6 / v"},
			{"with x as (select k, g, 6 / v as a from t) select coalesce(g, a) as c, max(k), count(*) over () from x group by c", "division by zero in /", "6 / v"},
		} {
			for seed := range uint64(6) {
				d.i.e.SetSeed(seed)
				got := d.i.query(tc.src)
				is.Equal(t, fmt.Sprintf("s4ql: %v (at offset %v)", tc.message, strings.Index(tc.src, tc.at)), got.message, tc.src)
				is.Equal(t, 0, len(got.rows), tc.src)
			}
		}
	})

	t.Run("should give and sort by the values that it carries, also where two columns have one", func(t *testing.T) {
		d := answersDuo(t)
		for _, src := range []string{
			"with x as (select k, g, k * 2 as a, k - g as b from t) select a, b, a, count(*) over (), row_number() over (order by b, k) from x order by b desc, a",
			"with x as (select k, g, k * 2 as a, k - g as b from t) select b, coalesce(a, b) as c, k, count(*) over () from x order by c, k limit 3",
			"with x as (select k, g, k * 2 as a, k - g as b from t) select k, row_number() over (partition by b order by a desc, k) from x order by b, k limit 3",
			"with x as (select k, (select max(w) from e where e.k = t.k) as a from t) select a, coalesce(k, a), count(*) over () from x order by k",
			"with x as (select k, (select max(w) from e) as a, 'q' as b from t) select a, b, coalesce(k, a), count(*) over () from x order by k",
			"with x as (select k, ? as a, v is null as b from t) select a, b, count(*) over () from x order by k",
		} {
			args := []any{}
			if strings.Contains(src, "?") {
				args = append(args, int64(4))
			}
			want := d.o.runAsWritten(t, src, args...)
			is.Equal(t, "", want.err, src)
			d.draws(strings.Contains(src, "order by k") || strings.Contains(src, "limit"), src, args...)
		}
	})
}

func TestEngine_windowEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, q := range []string{"create table t (k int primary key, a int) strict, without rowid",
		"insert into t values (1, 1)", "insert into t values (2, 1)", "insert into t values (3, 2)", "insert into t values (4, 2)"} {
		is.Equal(t, "", i.exec(q).err, q)
	}
	for _, tc := range []struct {
		src, windows, windowed, rows, order string
		drawn                               bool
	}{
		{"select k, count(*) over () from t where k > 1 order by k limit 2", "1", "3", "2", "sorted", false},
		{"select k, row_number() over (order by k), row_number() over (order by k), count(*) over () from t", "3", "4", "4", "", true},
		{"select a, count(*) over () from t group by a order by a limit 1", "1", "2", "1", "sorted", false},
		{"select k, count(*) over () from t order by a", "1", "4", "4", "sorted", true},
		{"select k, count(*) over () from t order by k limit 0", "1", "0", "", "sorted", false},
		{"select k from (select k, a, row_number() over (partition by a order by k desc) as rn from t) where rn = 1 order by k", "1", "4", "2", "sorted", false},
		{"select k, row_number() over (order by k) from (select k, count(*) over () as n from t order by k limit 3) where k > 1", "2", "6", "2", "", false},
		{"select k from (select k, count(*) over () as n from t) order by k limit 0", "1", "0", "0", "sorted", false},
		{"select x from (select k as x from (select k, count(*) over () as n from t where a = 1)) order by x", "1", "2", "2", "sorted", false},
		{"select k from (select k, row_number() over (order by k) as n from t order by k limit 3) where n > 1", "1", "4", "2", "", false},
		{"select k, count(*) over () from t where a = 1 union all select k, row_number() over (order by k) from t", "2", "6", "6", "", false},
		{"select a, count(*) over () from t group by a union all select k, 0 from t", "1", "2", "6", "", false},
		{"select k from (select k, row_number() over (partition by a order by k) as rn from t) where rn = 1 union all select n from (select count(*) over () as n from t) order by k", "2", "8", "6", "sorted", false},
		{"select k, count(*) over () from (select k, count(*) over () as n from t where k < 3 union all select k, 1 from t where k = 4) order by k, n", "2", "5", "3", "sorted", false},
		{"select n from (select n, row_number() over (order by k, n) as rn from (select k, count(*) over () as n from t union select k, a from t)) where rn = 1 union all select k from t where a = 1", "2", "12", "3", "", false},
		{"select k from t", "", "", "4", "", true},
	} {
		is.Equal(t, "", i.query(tc.src).err, tc.src)
		ev, _ := h.last(t)
		is.Equal(t, tc.windows, ev["statement.windows"], tc.src)
		is.Equal(t, tc.windowed, ev["statement.windows.rows"], tc.src)
		is.Equal(t, "", ev["statement.windows.carried"], tc.src)
		is.Equal(t, tc.order, ev["statement.order"], tc.src)
		is.Equal(t, tc.drawn, ev[engine.AttrDirection] != "", tc.src)
		// A body with an ORDER BY of its key has no order that a draw decides.
		is.True(t, !strings.Contains(tc.src, "from t order by k limit 3") || ev["statement.bodies.direction"] == "", tc.src, ev["statement.bodies.direction"])
		if tc.rows != "" {
			is.Equal(t, tc.rows, ev[engine.AttrRows], tc.src)
		}
	}
	for src, carried := range map[string]string{
		"select k, coalesce(k, b), b, count(*) over () from (select k, a + 1 as b, a + 2 as c from t)":                         "1",
		"select b, c, k, count(*) over () from (select k, a + 1 as b, a + 2 as c from t)":                                      "2",
		"select coalesce(k, b), count(*) over () from (select k, a + 1 as b from t) group by 1":                                "1",
		"select n from (select coalesce(k, b), count(*) over () as n from (select k, a + 1 as b from t)) where n > 0":          "1",
		"select k, b from (select k, a + 1 as b from t)":                                                                       "",
		"select b, count(*) over () from (select k, a + 1 as b from t) union all select b, 1 from (select a + 1 as b from t)":  "1",
		"select coalesce(k, b), count(*) over () from (select k, 7 as b, a + 1 as c from t) where k > 1 order by k, b limit 1": "",
	} {
		got := i.query(src)
		is.Equal(t, "", got.err, src+" "+got.message)
		ev, _ := h.last(t)
		is.Equal(t, carried, ev["statement.windows.carried"], src)
	}
}

// hasWindow reports whether s is a select with a window function.
func hasWindow(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && stmttest.HasWindow(sel)
}

// judgeWindow compares the answer got of the engine to the call c of the select s with a window function,
// and the event of the statement, or nil, with [stmttest.WindowModel] on the database of o, as
// [judgeDistinct] does, and its rows with those that SQLite gives for the text.
func judgeWindow(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	args := oracleArgs(c.Args)
	text := o.run(t, c.Src, args...)
	if strings.Contains(text.err, "no such ") {
		if got.err != text.err || got.offset != text.offset {
			return fail("the engine gives %v, and SQLite %v", got, text)
		}
		return ""
	}
	tables := o.joinTables(t, s)
	if forced != nil && forced.Index != "" && !slices.ContainsFunc(tables[0].Indexes, func(ix stmttest.TableIndex) bool { return ix.Name == forced.Index }) {
		forced = nil
	}
	m, err := stmttest.PlanWindow(s, args, tables, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of window functions does not hold the statement: %v", err)
	}
	outcome := o.outcome(t, s, got, event)
	if outcome.Refused != "" && m.Refusal() == "" {
		return fail("the engine refuses it with %v, and the rules do not", got.message)
	}
	failure, err := m.Judge(outcome, count)
	switch {
	case err != nil:
		return fail("the model of window functions fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && text.err == "1/1: integer overflow" && s.GroupBy != nil && strings.Contains(strings.ToLower(c.Src), "sum("):
		// The running total of a group can overflow in the order in which SQLite reads its rows for the
		// text, and not in that of the access, for which the model has computed it.
		if count != nil {
			count("an overflow of a sum in SQLite's order of the rows alone")
		}
	case got.err == "" && c.Query && (text.err != "" || text.String() != got.String() || m.Total() && !slices.Equal(text.rows, got.rows)):
		return fail("the engine gives %v, and SQLite for the text %v", got, text)
	}
	if failure := judgeAdvice(c, got, count); failure != "" {
		return fail("%v", failure)
	}
	countNeeds("a window function", got, event, count)
	if got.err != "not supported" && c.Follows != "" && count != nil {
		count("advice followed: " + c.Follows)
	}
	return ""
}

// checkWindowModel runs the call c of the select s with a window function on both instances of the pair and
// compares each with SQLite, as [judgeWindow] says: the other instance reads every row of the table.
func (p *pair) checkWindowModel(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	kinds := "windows: "
	if p.uniqueOrders {
		kinds = p.adviceOf(c)
	}
	return p.checkModel(c, kinds, "window function", func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		return judgeWindow(p.t, p.o, c, s, got, event, forced, count)
	})
}

// checkWindow runs the call c of the select s with a window function, which no profile wrote for the
// model. The model judges it if it holds it. Otherwise its rows are compared with SQLite's, as a multiset
// where neither a LIMIT nor ORDER BY makes their order total, and an error that s4ql has alone with what
// the text can fail by. The sign of a zero that GROUP BY computes is excused where it follows the access, as
// [stmttest.ZerosError] says.
func (p *pair) checkWindow(c stmttest.Call, s *stmt.Select) string {
	t := p.t
	t.Helper()
	run := p.i.execValues
	if c.Query {
		run = p.i.queryValues
	}
	got := run(c.Src, values(c.Args))
	p.last = got
	args := oracleArgs(c.Args)
	kind, failure := checkArguments(c, got)
	want := p.o.run(t, c.Src, args...)
	evaluated := func(err string) bool { return err == tooBig || err == "1/1: integer overflow" }
	var zeros stmttest.ZerosError
	if kind == "" && c.Query && (got.err != "not supported" || stmttest.WindowRefusal(got.message)) && (want.err == "" || got.err != want.err || want.err == "1/1: integer overflow") {
		m, err := stmttest.PlanWindow(s, args, p.o.joinTables(t, s), nil, p.o.joinRows(t))
		errors.As(err, &zeros)
		if err == nil {
			// The model can also find while it computes that it does not hold the statement.
			_, forward := m.Failure(false)
			_, backward := m.Failure(true)
			if forward == nil && backward == nil {
				return p.checkWindowModel(c, s)
			}
		}
	}
	p.y.add(c.Src, got)
	if kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	p.y.compared()
	p.prev, _ = p.o.changes(t)
	rows := func(a answer) []string {
		if s.Limited() || stmttest.TotalWindowOrder(s, p.o.joinTables(t, s)) {
			return a.rows
		}
		return slices.Sorted(slices.Values(a.rows))
	}
	unsigned := func(a answer) answer {
		// The values of a row, whose texts are quoted.
		value := regexp.MustCompile(`"(?:[^"\\]|\\.)*"|[^,]+`)
		a.rows = slices.Clone(a.rows)
		for i, row := range a.rows {
			row := value.FindAllString(row, -1)
			for _, at := range zeros.Results {
				if row[at] == "real -0" {
					row[at] = "real 0"
				}
			}
			a.rows[i] = strings.Join(row, ",")
		}
		return a
	}
	switch {
	case got.err == "not supported":
		p.y.excused("a refusal of a window function that the model does not hold")
	case got.err == want.err && got.err != "" && got.offset == want.offset:
	case (got.err == evaluationError || got.err == "1/1: integer overflow") && (want.err == "" || evaluated(want.err)):
		return p.unmodelled(c, got, false)
	case got.err != "" || want.err != "" && (!evaluated(want.err) || conditionsOf(s) < 2):
		return fmt.Sprintf("%q with %#v: the engine gives %v (%v), and SQLite %v", c.Src, c.Args, got, got.message, want)
	case want.err != "":
		p.y.excused("SQLite's error in a select with a window function and several conditions")
	case zeros.Results != nil && want.String() != got.String() && unsigned(got).String() == unsigned(want).String() && slices.Equal(rows(unsigned(got)), rows(unsigned(want))) && otherZero(t, p.o, c.Src, args, s, got, want):
		p.y.excused("the sign of a zero in GROUP BY, which follows the access")
	case c.Query && (got.String() != want.String() || !slices.Equal(rows(got), rows(want))):
		return fmt.Sprintf("%q with %#v: the engine gives %v %q, and SQLite %v %q", c.Src, c.Args, got, got.rows, want, want.rows)
	}
	return ""
}

func TestPair_checkWindow(t *testing.T) {
	setUp := func(t *testing.T, i *instance, y tally) *pair {
		t.Helper()
		p := newPair(t, i, y)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table w (k integer primary key, r real) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into w values (1, 1.5), (2, 0.0), (3, 1.5)"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table v (k int primary key, g int) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table u (k int primary key, g int) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into u values (1, 2), (2, 1), (3, 1)"}))
		return p
	}

	t.Run("should take the sum of a group that overflows only in SQLite's order of the rows", func(t *testing.T) {
		y := tally{}
		p := setUp(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{
			"create table s (k int primary key, g int, h int) strict, without rowid",
			"create index sg on s (g, h)",
			"insert into s values (1, 1, 9223372036854775807), (2, 1, -1), (3, 1, 1), (4, 2, 1), (5, 2, -2), (6, 2, 3)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
		}
		c := stmttest.Call{Src: "select g, count(*) over (), sum(h) from s where k > 0 group by g order by g", Query: true}
		is.Equal(t, "", p.checkWindowModel(c, stmtOf(c.Src).(*stmt.Select)))
		t.Log(y)
	})

	t.Run("should compare a statement that the model does not hold with SQLite, and excuse a refusal", func(t *testing.T) {
		y := tally{}
		p := setUp(t, newInstance(t, engine.Options{}), y)
		for _, src := range []string{
			"select r, count(*) over () from w",
			"select r, row_number() over (partition by r order by k) from w order by k limit 2",
			"select r, row_number() over (order by 1 / (k - 2), k) from w",
			"select r, row_number() over (order by nosuch, k) from w",
			"select r, row_number() over (order by r) from w",
			"select k, count(*) over () from v",
			"select *, count(*) over () from u order by k desc",
			"select *, row_number() over (order by g, k) as x from u order by x desc limit 2",
			"select b.*, count(*) over (), row_number() over (order by a.k) from u as a join u as b on b.k = a.g order by 4 desc",
			"select g as x, count(*) over () from u group by x order by 1",
			"select x'01', count(*) over () from u",
			"select g, count(*) over () from u group by g having count(*) > 1 or g = 2",
			"select g, 1 / (min(k) - 1), count(*) over () from u group by g order by count(*) desc, g limit 1",
			"select (k - 2) * 0.0, max(k), count(*) over () from u group by (k - 2) * 0.0",
			"select -r, max(k), count(*) over () from w group by -r",
			"select k as id, r, count(*) over () from w order by id desc",
			"select k, 1 / (k - 2), count(*) over () from w order by missing",
			"select r, count(*) over () from w group by r order by r desc",
			"select (a.k - 2) * 0.0, max(a.k), count(*) over () from u as a join u as b on b.k = a.k group by (a.k - 2) * 0.0",
			"select x.k, row_number() over (order by x.g) from u as x",
			"select u.k, row_number() over (order by u.g) from u",
			"select x.k, row_number() over (order by x.g) from u as \"x y\" join u as x on x.k = \"x y\".g",
			"select k, row_number() over (order by g) from u as \"a.b\"",
			"select \"x, y\".k, row_number() over (order by g) from u as \"x, y\"",
			"select row_number() over (order by a.k) from u as a join u as b on b.k = a.k and c.k = a.k join u as c on c.k = b.k",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Query: true}), src)
		}
		is.Equal(t, 1, y["excused: a refusal of a window function that the model does not hold"])
		is.Equal(t, 1, y["reached: windows: window function over no row"])
	})

	t.Run("should excuse the sign of a zero that follows the access, and not another value", func(t *testing.T) {
		y := tally{}
		p := setUp(t, newInstance(t, engine.Options{}), y)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table z (k int primary key, g int) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "create index zg on z (g desc)"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into z values (1, -1), (2, 2), (3, 1)"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "select g * 0.0, count(*) over () from z group by g * 0.0", Query: true}))
		is.Equal(t, 1, y["excused: the sign of a zero in GROUP BY, which follows the access"])

		// The maximum decides the row of a, and not that of b.
		const pairs = "select (a.k - 2) * 0.0, (b.k - 3) * 0.0, max(a.k), count(*) over () from q as a join q as b on b.g = a.k group by (a.k - 2) * 0.0, (b.k - 3) * 0.0"
		joined := func(options engine.Options, y tally) string {
			p := setUp(t, newInstance(t, options), y)
			for _, src := range []string{
				"create table q (k int primary key, g int) strict, without rowid",
				"create index qg on q (g)",
				"insert into q values (1, 1), (2, 2), (3, 3), (4, 1)",
			} {
				is.Equal(t, "", p.step(stmttest.Call{Src: src}))
			}
			return p.step(stmttest.Call{Src: pairs, Query: true})
		}
		y = tally{}
		is.Equal(t, "", joined(engine.Options{}, y))
		is.Equal(t, 0, y["excused: a refusal of a window function that the model does not hold"])
		s, err := stmt.Check(pairs)
		is.NotError(t, err)
		q := stmttest.JoinTable{Columns: []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true, Place: 1}, {Name: "g", Type: "INT"}}}
		_, err = stmttest.PlanWindow(s.(*stmt.Select), nil, []stmttest.JoinTable{q, q}, nil, p.o.joinRows(t))
		var undecided stmttest.ZerosError
		is.True(t, errors.As(err, &undecided))
		is.EqualSlice(t, []int{1}, undecided.Results)
		var loser engine.Options
		loser.Plant("groupNoWinner")
		out := joined(loser, nil)
		is.True(t, strings.Contains(out, "and SQLite"), out)

		var reversed engine.Options
		reversed.Plant("groupRankReverse")
		p = setUp(t, newInstance(t, reversed), nil)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table z (k int primary key, g int, h int) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "create index zg on z (g desc, h)"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into z values (1, -1, 1), (2, 2, 1), (3, 1, 2)"}))
		out = p.step(stmttest.Call{Src: "select g * 0.0, h, count(*) over () from z group by h, g * 0.0 order by count(*) desc, h, g * 0.0 limit 4", Query: true})
		is.True(t, strings.Contains(out, "and SQLite"), out)

		var first engine.Options
		first.Plant("groupNoWinner")
		p = setUp(t, newInstance(t, first), nil)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table o (x int, y int, primary key (x, y)) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into o values (1, 1), (2, 1), (3, 1), (3, 2)"}))
		for _, src := range []string{
			"select (k - 2) * 0.0, max(k), count(*) over () from u group by (k - 2) * 0.0",
			"select (k - 2) * 0.0, max(k) + 0, count(*) over () from u group by (k - 2) * 0.0",
			"select (k - 2) * 0.0, count(*) over () from u group by (k - 2) * 0.0 having max(k) > 0",
			"select (a.k - 2) * 0.0, max(a.k), count(*) over () from u as a join u as b on b.k = a.k group by (a.k - 2) * 0.0",
			// Every row of the maximum has its value, also where the key has another column.
			"select (x - 2) * 0.0, max(x), count(*) over () from o group by (x - 2) * 0.0",
		} {
			out = p.step(stmttest.Call{Src: src, Query: true})
			is.True(t, strings.Contains(out, "and SQLite"), out)
		}

		var options engine.Options
		options.Plant("windowCountGroupRows")
		p = setUp(t, newInstance(t, options), nil)
		got := p.step(stmttest.Call{Src: "select g * 0.0, count(*) over () from u group by g * 0.0", Query: true})
		is.True(t, strings.Contains(got, "and SQLite"), got)
	})

	t.Run("should pass a value over the length limit that both refuse", func(t *testing.T) {
		p := setUp(t, newInstanceLimited(t, engine.Options{}, nil, 1000), tally{})
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table l (k int primary key, s text) strict, without rowid"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into l values (1, '" + strings.Repeat("x", 600) + "')"}))
		is.Equal(t, "", p.step(stmttest.Call{Src: "select k, s || s, count(*) over () from l", Query: true}))
		is.Equal(t, tooBig, p.last.err)
	})

	t.Run("should find a wrong number where the model does not hold the statement", func(t *testing.T) {
		var options engine.Options
		options.Plant("windowPartitionLost")
		p := setUp(t, newInstance(t, options), nil)
		got := p.step(stmttest.Call{Src: "select r, row_number() over (partition by r order by k) from w order by k limit 2", Query: true})
		is.True(t, strings.Contains(got, "and SQLite"), got)
	})

	t.Run("should find another order where the ORDER BY is total", func(t *testing.T) {
		var options engine.Options
		options.Plant("descAscends")
		p := setUp(t, newInstance(t, options), nil)
		for _, src := range []string{
			"select k, r, count(*) over () from w order by k desc",
			"select k as id, r, count(*) over () from w order by id desc",
			"select k, r, row_number() over (order by k) as n from w order by n desc",
			"select r, row_number() over (partition by r order by k) as n from w order by r, n desc",
			"select k, 1 as c, row_number() over (order by k) as n from w order by c, n desc",
		} {
			got := p.step(stmttest.Call{Src: src, Query: true})
			is.True(t, strings.Contains(got, "and SQLite"), got)
		}
	})
}
