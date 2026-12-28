package engine_test

import (
	"log/slog"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

func TestEngine_limitDecidedByText(t *testing.T) {
	// pinTables are p, with a key of three columns, the unique sets (e), which takes NULL, (g, u), and (r, h), and an index on
	// h; q, whose rows are those of p by its columns g and d; and z, with both zeros in a REAL. The rows of p tie in every
	// column alone, and those that tie differ in t.
	pinTables := []string{
		"create table p (g int, d text, k int, e text unique, u int not null, h int not null, n int, r real not null, t text not null, primary key (g, d, k), unique (g, u), unique (r, h)) strict, without rowid",
		"create index p_h on p (h)",
		`insert into p values (1, 'a', 1, 'x', 1, 1, null, 0.5, 't1'), (1, 'a', 2, null, 2, 1, null, 1.5, 't2'), (1, 'a', 3, null, 3, 2, 7, 0.5, 't3'),
			(1, 'b', 1, 'y', 4, 2, 7, 1.5, 't4'), (2, 'a', 1, null, 1, 3, 5, -0.0, 't5'), (2, 'a', 2, 'z', 2, 3, 5, 2.5, 't6'),
			(2, 'b', 3, 'w', 3, 4, null, 0.0, 't7'), (3, 'c', 1, null, 1, 5, 1, 0.0, 't8')`,
		"create table q (k int primary key, g int not null, d text not null, w int, c text unique) strict, without rowid",
		"create index q_g on q (g, d)",
		"insert into q values (1, 1, 'a', 5, 'c1'), (2, 1, 'a', 6, null), (3, 1, 'b', 5, null), (4, 2, 'a', null, 'c4'), (5, 4, 'a', 5, null)",
		"create table z (k int primary key, r real, h int, b blob) strict, without rowid",
		"create index z_r on z (r, h)",
		"insert into z values (1, 0.0, 1, x'00'), (2, -0.0, 1, x'00'), (3, 0.0, 2, null), (4, -0.0, 2, x''), (5, 1.0, 1, x''), (6, null, 2, null)",
	}

	t.Run("should take a column that a condition pins as one that the ORDER BY has, and give SQLite's rows by every access and in every draw", func(t *testing.T) {
		d := newDuo(t, 0, pinTables...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			// The whole primary key, a part of it with the rest in the order, in any place of the text and either way round.
			{src: "select t from p where g = 1 and d = 'a' and k = 2 limit 1"},
			{src: "select t from p where k = ? and d = ? and g = ? limit 5", args: []any{int64(2), "a", int64(1)}},
			{src: "select t from p where g = 1 and d = 'a' order by k desc limit 1"},
			{src: "select t from p where 'a' = d and ? = g order by k limit 2", args: []any{int64(1)}},
			{src: "select * from p where g = 1 order by d desc, k limit 3"},
			{src: "select * from p where k = 1 order by d, g desc limit 3"},
			{src: "select t from p where (g = 1 and (n is null or n = 7)) and d = 'a' order by k limit 2"},
			{src: "select t from p where g = 1 and g = 2 and d = 'a' order by k limit 2"},
			{src: "select t from p where g = ? and d = 'a' order by k limit 2", args: []any{nil}},
			{src: "select x.t from p as x where x.g = 1 order by x.d, x.k limit 2"},
			{src: "select t as g from p where g = 1 and d = 'a' order by k limit 2"},
			{src: "select t from p where g = 1 order by h, d, n, k limit 3"},
			// An expression without a column, and a subquery that is not correlated, have one value.
			{src: "select t from p where g = ? + 1 and d = lower('A') order by k limit 1", args: []any{int64(0)}},
			{src: "select t from p where g = (select min(g) from q) and d = 'a' order by k limit 2"},
			{src: "select t from p where g = (select g from q where k = 9) and d = 'a' order by k limit 2"},
			// A unique set, whose pinned columns may take NULL.
			{src: "select t from p where e = 'x' limit 1"},
			{src: "select t from p where g = 2 order by u desc limit 2"},
			{src: "select t from p where u = 1 order by g limit 2"},
			{src: "select g, w from q where c = 'c4' limit 3"},
			// A pinned REAL can hold both zeros, which are equal to the unique set.
			{src: "select r, t from p where r = 0.0 order by h limit 3"},
			{src: "select r, t from p where h = 3 order by r limit 3"},
			// Joins, whose ON pins as WHERE does, but for that of a left join.
			{src: "select p.t, q.k from p join q on q.g = p.g and q.d = p.d where p.g = 1 order by p.d, p.k, q.k limit 4"},
			{src: "select p.t, q.k from p join q on q.g = p.g and p.g = 1 and q.k = 2 order by p.d desc, p.k limit 4"},
			{src: "select p.t, q.k from q left join p on p.g = q.g and p.d = q.d where q.k = 1 and p.g = 1 order by p.d, p.k desc limit 4"},
			{src: "select p.t, q.k from q left join p on p.g = q.g and p.d = q.d and p.k = 1 where q.g = 1 order by q.k, p.g, p.d, p.k limit 4"},
			// Subqueries: for a correlated one, a column of the statement around it has one value.
			{src: "select k from q where g = (select g from p where e = 'x' limit 1) order by k"},
			{src: "select k, (select p.t from p where p.g = q.g and p.d = q.d order by p.k desc limit 1) from q order by k"},
			{src: "select k from q where g in (select g from p where d = 'a' and k = 1 order by g limit 2) order by k"},
			{src: "select k from q where exists (select 1 from p where p.g = q.g limit 1) order by k"},
			{src: "select k from q where not exists (select t from p where p.g = q.g and h > 1 order by h limit 3) order by k"},
			{src: "select k from q where exists (select 1 from p where p.g = q.g limit 0) order by k"},
			// DISTINCT, whose rows a pinned column tells no more apart than the order does.
			{src: "select distinct g from p where g = 1 limit 1"},
			{src: "select distinct g, h from p where g = 1 order by h desc limit 2"},
			{src: "select distinct g + 1, h from p where g = 1 order by h limit 2"},
			{src: "select distinct h * 2, h, g from p order by h, g desc limit 4"},
			{src: "select distinct t, k from p where g = 1 and d = 'a' order by k desc limit 1"},
			{src: "select distinct n, d, k, t from p where g = 1 order by d, k limit 3"},
			{src: "select distinct r, h, k from z where k = 1 order by r limit 3"},
			// The rows of a body, of a join with one, and those that a body limits.
			{src: "select t from (select g, d, k, t from p) where g = 1 order by d, k limit 2"},
			{src: "with x as (select g, d, k, t, count(*) over () as c from p) select t, c from x where g = 1 and d = 'a' order by k desc limit 2"},
			{src: "with x as (select g, d, count(*) as c from p group by g, d) select c from x where g = 1 order by d limit 1"},
			{src: "select c from (select g, d, max(e) as c from p group by g, d) where g = 1 and d = 'a' limit 1"},
			{src: "select h from (select h, g from p union all select w, g from q) where g = 1 order by h limit 3"},
			{src: "with x as (select e, t, g, d, k, count(*) over () as c from p) select t, c from x where e = 'x' limit 1"},
			{src: "with x as (select t, k from p where g = 1 and d = 'a' order by k desc limit 2) select t from x order by t"},
			{src: "select x.c, q.k from q join (select g, d, count(*) as c from p group by g, d) as x on x.g = q.g where x.d = 'a' and x.g = 1 order by q.k limit 2"},
			// A window function sees every row, and a number needs the same as a LIMIT.
			{src: "select t, count(*) over () from p where g = 1 and d = 'a' order by k limit 2"},
			{src: "select t, row_number() over (order by d, k desc) from p where g = 1 order by d, k limit 3"},
			{src: "select t, row_number() over (partition by h order by u) from p where g = 1 order by u"},
			{src: "select t, row_number() over (order by k) from (select g, d, k, t from p) where g = 1 and d = 'a' order by k"},
		} {
			d.draws(true, c.src, c.args...)
		}
		// The rows of an update or a delete that a subquery with a LIMIT finds.
		d.run("update q set w = 9 where k in (select k from q where g = 1 and d = 'a' order by k limit 1)").ok()
		d.run("delete from q where k = (select k from p where g = 2 and d = 'a' order by k desc limit 1)").ok()
		d.run("insert into q select 20 + k, g, d, h, t from p where g = 1 and d = 'a' order by k desc limit 2").ok()
		d.same()
	})

	t.Run("should take an order that ties rows that show the same, and give SQLite's rows by every access and in every draw", func(t *testing.T) {
		d := newDuo(t, 0, pinTables...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{src: "select 1 from p where h = 1 limit 1"},
			{src: "select 1, 'a', null, ? from p limit 3", args: []any{1.5}},
			{src: "select 1 from p limit 20"},
			{src: "select n from p order by n limit 1"},
			{src: "select n from p order by n desc limit 5"},
			{src: "select n + 1 as m, n is null, n from p order by n limit 4"},
			{src: "select g from p where g = 1 limit 2"},
			{src: "select g, h, h * g as y, upper(d) from p where g = 1 order by h, d limit 3"},
			{src: "select b from z order by b limit 5"},
			{src: "select h from z where r = 0.0 order by h limit 3"},
			{src: "select h from z order by r, h limit 5"},
			{src: "select (select min(k) from q), g from p order by g limit 4"},
			// The rows of a table that is told apart show every column, also a REAL.
			{src: "select p.t, p.r from p join q on q.g = p.g where p.d = 'a' order by p.g, p.k limit 7"},
			{src: "select q.w, p.h from q left join p on p.g = q.g order by q.k, p.h limit 6"},
			{src: "select q.w, q.c from p join q on q.g = p.g where q.k = 2 limit 2"},
			{src: "select p.h from q left join p on p.g = q.g order by p.h desc limit 6"},
			{src: "select k from q where g = (select h from p where h = 1 limit 1) order by k"},
			{src: "select k from q where g in (select g from p order by g limit 3) order by k"},
			{src: "select k, (select p.h from p where p.g = q.g order by p.h limit 1) from q order by k"},
			// A column of the statement around a subquery has one value, which every row of the subquery shows.
			{src: "select * from q where g > 0 and (? || d) > (select c from p where n is null limit ?) order by k", args: []any{"b", int64(1)}},
			{src: "select w, w from q where k < 5 and k < (select w from p order by h desc limit 1) order by k limit 3"},
			{src: "select k, g from q where g < (select q.w from p where n is null limit 1) order by k"},
			{src: "select k, g from q where k <= (select w from p where p.g > 1 order by h desc limit 1) order by k"},
			{src: "select k, (select q.c from p where p.g = q.g limit 1), (select q.d from p order by p.t limit 0) from q order by k"},
			{src: "select k, (select z.r from q where q.k > z.k order by q.w limit 1) from z order by k"},
			{src: "select k from q where w in (select q.k + 4 from p where p.g = q.g order by h limit 3) order by k"},
			{src: "select k from q where w not in (select q.w from p where p.g = q.g limit 2) order by k"},
			{src: "with x as (select g from p order by g limit 5) select g, count(*) from x group by g order by g"},
			{src: "select h from (select h, d from p where h = 1 and d = 'a' limit 2) order by h"},
			{src: "select h from p where d = 'a' order by h limit 3"},
			{src: "select k, t from q left join (select 1 as one) on one = 1 left join p on p.k = q.k and p.g = 1 and p.d = 'a' where q.g = (select h from p order by h limit 1) order by q.k, p.g"},
		} {
			d.draws(true, c.src, c.args...)
		}
	})

	t.Run("should refuse a LIMIT that the text does not decide", func(t *testing.T) {
		d := newDuo(t, 0, pinTables...)
		const (
			tied     = "LIMIT under an ORDER BY that can tie"
			none     = "LIMIT without ORDER BY"
			join     = "LIMIT on a join without ORDER BY on all primary keys"
			body     = "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY"
			distinct = "LIMIT on SELECT DISTINCT under an ORDER BY that can tie"
			number   = "row_number under an ORDER BY that can tie"
		)
		for _, c := range []struct{ src, what, at string }{
			// The rest of the key is not in the order.
			{"select t from p where g = 1 order by d limit 2", tied, "2"},
			{"select t from p where g = 1 and d = 'a' limit 2", none, "2"},
			// A side of an OR, also one that every row passes, pins nothing.
			{"select t from p where g = 1 and (d = 'a' or d = 'b') order by k limit 2", tied, "2"},
			{"select t from p where (g = 1 or g = 1) and d = 'a' order by k limit 2", tied, "2"},
			{"select g from p where g = 1 or h = 1 limit 2", none, "2"},
			// Neither do IS NULL, IN, a bound, another column, and a comparison that is computed for each row.
			{"select t from p where e is null limit 2", none, "2"},
			{"select n from p where n is null limit 2", none, "2"},
			{"select t from p where g in (1) and d = 'a' order by k limit 2", tied, "2"},
			{"select t from p where g >= 1 and g <= 1 and d = 'a' order by k limit 2", tied, "2"},
			{"select t from p where g = k and d = 'a' order by k limit 2", tied, "2"},
			{"select t from p where g + 0 = 1 and d = 'a' order by k limit 2", tied, "2"},
			{"select t from p where g = h and d = 'a' order by k limit 2", tied, "2"},
			{"select b from z where b = randomblob(1) limit 2", none, "2"},
			// A set with a column that takes NULL does if a condition pins that one, and not if the order has it.
			{"select t from p order by e limit 2", tied, "2"},
			{"select u from p where t = 't1' order by e limit 2", tied, "2"},
			// A REAL that ties can show either zero, also inside an expression.
			{"select r from z where r = 0.0 limit 2", none, "2"},
			{"select r from z order by r limit 2", tied, "2"},
			{"select r + 1.0 from z order by r limit 2", tied, "2"},
			{"select r, h from z where h = 1 order by r limit 2", tied, "2"},
			// A column that the order does not decide.
			{"select 1, t from p where g = 1 limit 1", none, "1"},
			{"select h, n + 1 from p order by h limit 2", tied, "2"},
			{"select coalesce(h, n) from p order by h limit 2", tied, "2"},
			{"select * from p order by g, d limit 2", tied, "2"},
			{"select h, randomblob(1) from p order by h limit 2", tied, "2"},
			{"select h, (select count(*) from q where q.g = p.h) from p order by h limit 2", tied, "2"},
			// The alias of an expression is no column.
			{"select lower(t) as x from p order by x limit 2", tied, "2"},
			{"select h, count(*) over () from p order by h limit 2", tied, "2"},
			// Joins: the ON of a left join leaves out no row, and each table that shows needs what tells its rows apart.
			{"select p.t, q.k from q left join p on p.g = q.g and p.d = q.d and p.k = 1 where q.g = 1 order by q.k, p.g, p.d limit 4", join, "4"},
			{"select p.k from q left join p on p.g = q.g and p.k = 1 limit 4", join, "4"},
			{"select q.w from q left join p on p.g = q.g and q.k = 1 order by p.g, p.d, p.k limit 4", join, "4"},
			{"select p.t from p join q on q.g = p.g where q.k = 1 order by p.d limit 2", join, "2"},
			{"select p.t from p join q on q.g = p.g order by q.k limit 2", join, "2"},
			// Subqueries.
			{"select k from q where g = (select k from p where g = 1 limit 1)", none, "1"},
			{"select k from q where g in (select k from p where g = 1 order by d limit 1)", tied, "1"},
			{"select k, (select p.t from p where p.g = q.g order by p.d limit 1) from q", tied, "1"},
			{"select k + 1 from q where g = (select k from p order by g limit 1)", tied, "1"},
			{"select k, g from q where k = (select u from p order by h limit 1)", tied, "1"},
			{"delete from q where k in (select k from p order by g limit 1)", tied, "1"},
			// DISTINCT, GROUP BY, a compound, and a body.
			{"select distinct g, h from p where g = 1 limit 2", "LIMIT on SELECT DISTINCT without ORDER BY", "2"},
			{"select distinct r + 1.0, r from z order by r limit 2", distinct, "2"},
			{"select distinct g from (select g, d, k from p) where g = 1 limit 2", "LIMIT on SELECT DISTINCT without ORDER BY", "2"},
			{"select distinct r from z where r = 0.0 limit 2", "LIMIT on SELECT DISTINCT without ORDER BY", "2"},
			{"select distinct g, h from p where g = 1 or h = 1 order by h limit 2", distinct, "2"},
			// Rows that are equal and show another zero, one of which a DISTINCT, a group, or a UNION gives, or all of them.
			{"select distinct r, h from z where h = 1 order by r limit 1", distinct, "1"},
			{"select distinct r, h + 1 from z where h = 1 order by r limit 1", distinct, "1"},
			{"select distinct p.r, q.k from p join q on q.g = p.g where q.k = 1 order by p.r limit 1", distinct, "1"},
			{"select r from (select distinct r from z where h = 1) where r = 0.0 limit 1", body, "1"},
			{"select r, c from (select r, h, count(*) as c from z group by r, h) where h = 1 order by r limit 1", body, "1"},
			{"select r from (select r from z union all select 2.0) where r = 0.0 limit 1", body, "1"},
			{"select r from (select r, h from z union all select r, k from z) where h = 1 order by r limit 1", body, "1"},
			{"select r from (select r from z union select 2.0) where r = 0.0 limit 1", body, "1"},
			{"select x.r from q join (select r from z union all select 2.0) as x on x.r = 0.0 where q.k = 1 limit 1", join, "1"},
			{"select g, d, count(*) from p where g = 1 group by g, d order by d limit 2", "LIMIT without ORDER BY on every GROUP BY column", "2"},
			{"select g, d from p where g = 1 union all select g, d from q where g = 1 order by d limit 2", "LIMIT on a compound SELECT whose rows can tie in the ORDER BY", "2"},
			{"select h from (select h, count(*) over () as c from p) order by h limit 2", body, "2"},
			{"select h from (select h from p) order by h limit 2", body, "2"},
			{"select 1 from (select h from p) limit 2", body, "2"},
			{"select t from (select g, d, k, t from p) where g = 1 order by d limit 2", body, "2"},
			{"select t from (select g, d, k, t from p) where g = 1 or d = 'a' order by d, k limit 2", body, "2"},
			{"select t from (select d, k, t from p where g = 1) order by d, k limit 2", body, "2"},
			// The body shows none of the sets that tell its rows apart without NULL.
			{"select t from (select e, t from p) where e = 'x' limit 2", body, "2"},
			// A correlated subquery that gives a column of its own table, which its outer columns do not pin.
			{"select k from q where g < (select p.n from p where p.g = q.g limit 1) order by k", none, "1"},
			{"select k from q where w > (select p.n from p where p.g = q.g order by p.h desc limit 1) order by k", tied, "1"},
			{"select t, row_number() over (order by d) from p where g = 1", number, "row"},
			{"select t, row_number() over (order by d, k) from p where g = 1 or h = 1", number, "row"},
		} {
			t.Run(c.src, func(t *testing.T) {
				d.t = t
				d.refused(c.what, c.at, c.src)
			})
		}
	})

	t.Run("should give an error on every run or on none where the rows that tie do not all fail", func(t *testing.T) {
		d := newDuo(t, 0, pinTables...)
		for range 20 {
			// The first row by the key passes, and the third divides by zero.
			is.Equal(t, "", d.i.query("select 1 from p where 10 / (k - 3) < 0 limit 1").err)
			is.Equal(t, "evaluation error", d.i.query("select 1 from p where 10 / (k - 3) < 0 limit 3").err)
		}
	})

	t.Run("should read no more rows than the LIMIT keeps where a key or an index holds the pinned columns and then the order", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range pinTables {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, want string }{
			{"select t from p where g = 1 and d = 'a' order by k limit 1", "primary_key delivered 1"},
			{"select t from p where g = 1 and d = 'a' order by k desc limit 1", "primary_key delivered 1"},
			{"select t from p where g = 1 order by d desc, k desc limit 2", "primary_key delivered 2"},
			{"select t from p where g = 1 order by u desc limit 1", "index sqlite_autoindex_p_3 delivered 1"},
			{"select t from p where e = 'x' limit 1", "index sqlite_autoindex_p_1 1"},
			{"select 1 from p where h = 3 limit 1", "index p_h 1"},
			{"select h from p order by h limit 1", "index p_h delivered 1"},
			{"select k from q where g = 1 and d = 'a' order by k desc limit 1", "index q_g delivered 1"},
			{"select n from p order by n limit 1", "full_scan sorted 8"},
			// A key that holds the order in another place is read whole and sorted.
			{"select t from p where g = 1 order by k, d limit 1", "primary_key sorted 4"},
		} {
			got := i.query(c.src)
			is.Equal(t, "", got.err, c.src, got.message)
			event, _ := h.last(t)
			access := event[engine.AttrAccess]
			for _, attr := range []string{engine.AttrIndex, engine.AttrOrder, engine.AttrRowsRead} {
				if event[attr] != "" {
					access += " " + event[attr]
				}
			}
			is.Equal(t, c.want, access, c.src)
		}
	})
}
