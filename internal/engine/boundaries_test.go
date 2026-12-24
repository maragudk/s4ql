package engine_test

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

func TestEngine_namesAtTheEdge(t *testing.T) {
	t.Run("should find the first column of the table as an element of IN and NOT IN", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		// The one row whose i is its k, so that no answer is right without the element k.
		w.exec("insert into t (k, i) values (6, 6)")
		for _, src := range []string{
			"select k from t where i in (k, 7)",
			"select k from t where i not in (k, 7)",
			"select k from t where i in (7, k)",
			"select k from t where k in (k)",
		} {
			is.True(t, len(w.same(false, src).rows) > 0, src)
		}
	})

	t.Run("should refuse the first of two aliases in the text, of the statement and of its subqueries", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("alias in WHERE", "z = 10", "select i as z from t where z = 10 and k = (select k as m from u where m = 1 group by k)")
		w.refused("alias in WHERE", "m = 1", "select i as z from t where k = (select k as m from u where m = 1 group by k) and z = 10")
		w.refused("alias in WHERE", "m = 1", "select k from t where k = (select k as m from u where m = 1 group by k) and i > (select k as n from u where n = 2 group by k)")
	})

	t.Run("should refuse the first of two aliases in one WHERE, and one in ON before one in WHERE", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("alias in WHERE", "y = 1", "select i as y, k + 1 as z from t where y = 1 and z = 2")
		w.refused("alias in WHERE", "z = 1", "select i as y, k + 1 as z from t where z = 1 and y = 2")
		for _, join := range []string{"join", "left join"} {
			w.refused("alias in ON", "z = b.k", "select a.i as y, a.k + 1 as z from t a "+join+" u b on z = b.k where y = 2")
		}
	})

	t.Run("should refuse an alias of an expression in an aggregate of ORDER BY, and give SQLite's error for one of an aggregate", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("alias in an expression of ORDER BY; write the expression that it names in its place", "a)", "select i + 1 as a, count(*) from t group by i order by max(a)")
		is.Equal(t, "1/1: misuse of aliased aggregate a", w.same(false, "select count(*) as a from t group by i order by max(a)").err)
	})
}

func TestEngine_aggregatesAtTheEdge(t *testing.T) {
	t.Run("should give SQLite's misuse of an aggregate inside an expression of WHERE and of ON", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for src, name := range map[string]string{
			"select count(*) from t where k + count(*) > 1":                                "count",
			"select count(*) from t where 1 < k + max(i)":                                  "max",
			"select count(*) from t where 1 + sum(i) < k":                                  "sum",
			"select count(*) from t where s in ('a', hex(max(b)))":                         "max",
			"select k from t where k = (select max(k) from u where k + count(*) > 1)":      "count",
			"select count(*) from t a join u b on a.k = b.k where a.k + count(*) > 1":      "count",
			"select count(*) from t a left join u b on a.k = b.k + count(*)":               "count",
			"select count(*) from t a left join u b on a.k = b.k where a.k + min(b.k) > 1": "min",
			"select i, count(*) from t where lower(s) = 'a' and k + sum(i) > 1 group by i": "sum",
		} {
			is.Equal(t, "1/1: misuse of aggregate: "+name+"()", w.same(false, src).err, src)
		}
	})

	t.Run("should refuse an expression of ORDER BY over groups whose types do not fit, and not order by another value", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("aggregate of type text in arithmetic", "max(s)", "select i, count(*) from t group by i order by max(s) + 1")
		w.refused("text compared with an integer", "max(s)", "select i, count(*) from t group by i order by max(s) = 1")
	})

	t.Run("should give SQLite's error for a result that ORDER BY sorts groups and joined rows by and that is too long, and go on", func(t *testing.T) {
		w := newSelectListTrio(t, 1000)
		for _, src := range []string{
			"select i, max(s) || ? as a from t where k = 1 group by i order by a",
			"select i, max(s) || ? as a from t where k = 1 group by i order by a, i limit 1",
			"select t.k, s || ? as a from t join u on t.k = u.k where t.k = 1 order by a",
			"select t.k, s || ? as a from t left join u on t.k = u.k where t.k = 1 order by a",
		} {
			// The text of the row is of two bytes.
			is.Equal(t, "18/18: string or blob too big", w.same(true, src, strings.Repeat("a", 999)).err, src)
			is.Equal(t, 1, len(w.same(true, src, strings.Repeat("a", 900)).rows), src)
		}
	})
}

func TestEngine_joinLimit(t *testing.T) {
	t.Run("should name both primary keys where it refuses a LIMIT on a join, and take the ORDER BY that it names", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		for _, join := range []string{"join", "left join"} {
			src := "select a.k from t a " + join + " u b on a.k = b.k"
			for _, by := range []string{"", " order by a.k", " order by b.k desc"} {
				w.refused("LIMIT on a join without ORDER BY on both primary keys; include a.k, b.k", "1", src+by+" limit 1")
			}
			is.Equal(t, 1, len(w.same(true, src+" order by a.k, b.k limit 1").rows), join)
		}
	})

	t.Run("should name the one primary key where it refuses a LIMIT on one table that has an alias", func(t *testing.T) {
		w := newSelectListTrio(t, 0)
		w.refused("LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key a.k", "1", "select a.k from t a limit 1")
		w.refused("LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key a.k", "1", "select a.k from t a order by a.i limit 1")
		is.Equal(t, 1, len(w.same(true, "select a.k from t a order by a.k limit 1").rows))
	})
}

// sorterEdge is SQLite and an engine under one length limit, which compare the longest text that a
// query takes as its first argument.
type sorterEdge struct {
	t     *testing.T
	i     *instance
	o     *oracle
	limit int
}

func newSorterEdge(t *testing.T) sorterEdge {
	t.Helper()
	const limit = 1000
	e := sorterEdge{t: t, i: newInstanceLimited(t, engine.Options{}, nil, limit), o: newOracle(t), limit: limit}
	e.o.lengthLimit(t, limit)
	e.exec("create table g (k int primary key, s text not null, i int not null) strict, without rowid")
	e.exec("insert into g values (1, 'b', 5)")
	return e
}

func (e sorterEdge) exec(src string) {
	e.t.Helper()
	is.Equal(e.t, "", e.o.run(e.t, src).err, src)
	is.Equal(e.t, "", e.i.exec(src).err, src)
}

// same is the answer of the engine to src, which has to be that of SQLite.
func (e sorterEdge) same(src string) answer {
	e.t.Helper()
	got := e.i.query(src)
	is.Equal(e.t, e.o.run(e.t, src).String(), got.String(), src)
	return got
}

// longest is the length of the longest text, from the length from up to the limit, that src takes as
// its argument in the engine. It requires the answer of SQLite from the engine at every length, or, where
// refused is not empty, "not supported" with that message above the length that it returns.
func (e sorterEdge) longest(from int, src, refused string) int {
	e.t.Helper()
	longest := from - 1
	for n := from; n <= e.limit; n++ {
		arg := []any{strings.Repeat("a", n)}
		want, got := e.o.run(e.t, src, oracleArgs(arg)...), e.i.queryValues(src, values(arg))
		if refused != "" && got.err == "not supported" {
			is.Equal(e.t, "", want.err, src)
			is.True(e.t, strings.Contains(got.message, refused), got.message)
			continue
		}
		is.Equal(e.t, want.String(), got.String(), fmt.Sprintf("%v with a text of %v bytes", src, n))
		if got.err == "" {
			is.Equal(e.t, n-1, longest, "a longer text after one that is too long")
			longest = n
		}
	}
	return longest
}

func TestEngine_sorterRecordLimit(t *testing.T) {
	t.Run("should measure an integer in the record of a sort of groups as SQLite does, at each end of its sizes", func(t *testing.T) {
		e := newSorterEdge(t)
		for _, c := range []struct {
			value int64
			bytes int
		}{
			{0, 0}, {1, 0}, {-1, 1}, {2, 1},
			{1<<7 - 1, 1}, {-1 << 7, 1}, {1 << 7, 2}, {-1<<7 - 1, 2},
			{1<<15 - 1, 2}, {-1 << 15, 2}, {1 << 15, 3}, {-1<<15 - 1, 3},
			{1<<23 - 1, 3}, {-1 << 23, 3}, {1 << 23, 4}, {-1<<23 - 1, 4},
			{1<<31 - 1, 4}, {-1 << 31, 4}, {1 << 31, 6}, {-1<<31 - 1, 6},
			{1<<47 - 1, 6}, {-1 << 47, 6}, {1 << 47, 8}, {-1<<47 - 1, 8},
			{math.MaxInt64, 8}, {-math.MaxInt64, 8},
		} {
			e.exec("delete from g")
			e.exec(fmt.Sprintf("insert into g values (1, 'b', %d)", c.value))
			// The header holds its own length, the type of the integer, and that of the text in two bytes.
			is.Equal(t, e.limit-4-c.bytes, e.longest(e.limit-16, "select ?, sum(i) from g group by s order by sum(i)", ""), fmt.Sprint(c.value))
		}
	})

	t.Run("should count a second byte for the length of the header of the record from 128 bytes on, as SQLite does", func(t *testing.T) {
		e := newSorterEdge(t)
		for nulls := 122; nulls <= 126; nulls++ {
			header := 1 + 1 + 2 + nulls
			if header >= 128 {
				header++
			}
			src := "select ?, sum(i)" + strings.Repeat(", null", nulls) + " from g group by s order by sum(i)"
			is.Equal(t, e.limit-header-1, e.longest(e.limit-header-4, src, ""), fmt.Sprint(nulls))
		}
	})

	t.Run("should measure no record for groups in the order of their one key, which SQLite sorts no second time", func(t *testing.T) {
		e := newSorterEdge(t)
		for _, src := range []string{
			"select ?, s from g group by s order by s",
			"select ?, s from g group by s order by s limit 1",
			"select ?, i from g group by i order by i desc",
			"select ?, k from g group by k order by k",
		} {
			is.Equal(t, e.limit, e.longest(e.limit-8, src, ""), src)
		}
	})

	t.Run("should count the sequence in the record of a sort of groups under a LIMIT, and only there, as SQLite does", func(t *testing.T) {
		e := newSorterEdge(t)
		// The record holds a header of the length and the types of the argument, in two bytes, of s,
		// and of i, and then the argument, one byte of s, and one of i; with a LIMIT also the type of
		// the sequence, which is 0 for the first group.
		for _, c := range []struct {
			src     string
			refused string
			limited int
		}{
			{src: "select ?, s, i from g group by s, i order by i, s"},
			{src: "select ?, s, i from g group by s, i order by i, s limit 1", limited: 1},
			{src: "select ?, s, i from g group by s, i order by i desc, s limit 1", limited: 1},
			// SQLite may need no sort here, so s4ql refuses what a sort would not take.
			{src: "select ?, s, i from g group by s, i order by s, i", refused: "ORDER BY record over the length limit for some grouping orders"},
			{src: "select ?, s, i from g group by s, i order by s, i limit 1", refused: "ORDER BY record over the length limit for some grouping orders", limited: 1},
		} {
			is.Equal(t, e.limit-7-c.limited, e.longest(e.limit-16, c.src, c.refused), c.src)
		}
	})

	t.Run("should count one byte for the sequence of the third group under a LIMIT, as SQLite does", func(t *testing.T) {
		e := newSorterEdge(t)
		e.exec("delete from g")
		e.exec("insert into g values (2, 'a', 5)")
		e.exec("insert into g values (3, 'b', 6)")
		// The record of the third group holds a header of the length and the types of i, the sequence, and
		// s, in two bytes, and then one byte of i, one of the sequence, which is 2, and s. SQLite takes a
		// record over the limit where an earlier one left a buffer that holds it, so only this group is long.
		e.exec("insert into g values (1, '" + strings.Repeat("z", e.limit-7) + "', 7)")
		const src = "select s, i from g group by s, i order by i, s"
		is.Equal(t, "", e.same(src+" limit 3").err)
		e.exec("update g set s = s || 'z' where k = 1")
		is.Equal(t, "", e.same(src).err)
		is.Equal(t, "18/18: string or blob too big", e.same(src+" limit 3").err)
	})

	t.Run("should give SQLite's error for an argument over the limit in any key of GROUP BY and in HAVING, also with no row", func(t *testing.T) {
		w := newSelectListTrio(t, 1000)
		for _, src := range []string{
			"select count(*) from e group by s || ?, k + 1",
			"select count(*) from e group by k + 1, s || ?",
			"select count(*) from e group by k + 1, s || 'a' having max(s) > ?",
		} {
			is.Equal(t, "18/18: string or blob too big", w.same(false, src, strings.Repeat("a", 1001)).err, src)
			is.Equal(t, "", w.same(false, src, strings.Repeat("a", 1000)).err, src)
		}
	})
}
