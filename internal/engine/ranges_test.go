package engine_test

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
)

func TestEngine_ranges(t *testing.T) {
	t.Run("should read each range of an OR once, in the order of the key, with overlaps, ties, and NULL", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select k from t where k < 3 or k > 7 order by k", nil, "t ranges primary_key: 4"},
			{"select k from t where k > 7 or k < 3 order by k desc", nil, "t ranges primary_key: 4"},
			{"select k from t where k < 3 or k > 7 order by k desc limit 1", nil, "t ranges primary_key: 1"},
			// Overlapping, touching, one in another, and twice the same.
			{"select k from t where k < 5 or k < 3 order by k", nil, "t ranges primary_key: 4"},
			{"select k from t where k >= 2 and k <= 5 or k >= 4 and k <= 6 order by k", nil, "t ranges primary_key: 5"},
			{"select k from t where k <= 3 or k > 3 order by k", nil, "t ranges primary_key: 9"},
			{"select k from t where k < 3 or k > 3 order by k", nil, "t ranges primary_key: 8"},
			{"select k from t where k < 3 or k = 3 order by k", nil, "t ranges primary_key: 3"},
			{"select k from t where k >= 2 and k <= 4 or k >= 2 and k <= 4 order by k", nil, "t ranges primary_key: 3"},
			// = and IN beside a range.
			{"select k from t where k = 1 or k > 7 order by k", nil, "t ranges primary_key: 3"},
			{"select k from t where k in (1, 9, 2) or k > 8 order by k", nil, "t ranges primary_key: 3"},
			// The next page of a list, by two columns of the key.
			{"select k from t where g > 1 or (g = 1 and k > 4) order by g, k limit 3", nil, "t ranges t_gv covering: 9"},
			{"select g, v, k from t where g > 1 or (g = 1 and v > 3) order by g, v, k limit 3", nil, "t ranges t_gv covering: 3"},
			{"select g, v, k from t where g < 4 or (g = 4 and v < 2) order by g desc, v desc, k desc limit 2", nil, "t ranges t_gv covering: 2"},
			// NULL in a range of the key, and one that an argument makes never true.
			{"select k from t where g = 1 and (v is null or v > 7) order by k", nil, "t ranges t_gv covering: 2"},
			{"select k from t where k < ? or k > 7 order by k", []any{nil}, "t ranges primary_key: 2"},
			{"select k from t where k < ? or k = ? order by k", []any{nil, nil}, "t ranges primary_key: 0"},
			// Ranges without a value between their ends.
			{"select k from t where (k > 5 and k < 3) or k = 9 order by k", nil, "t ranges primary_key: 1"},
			// A key that holds its second column in descending order.
			{"select g, s, k from t where g = 1 and (s < 'b' or s >= 'c') order by s, k desc", nil, "t ranges t_gs covering: 3"},
			// Rows that the cache sorts.
			{"select k, r from t where k < 3 or k > 7 order by r, k", nil, "t ranges primary_key: 4"},
			{"select k, r from t where k < 5 or k > 7 order by r desc, k desc limit 2", nil, "t ranges primary_key: 6"},
			// A condition beside the OR, and one inside a side that no key serves.
			{"select k from t where (k < 3 or k > 7) and r = 1.5 order by k", nil, "t ranges primary_key: 4"},
			{"select k from t where (k < 3 and r = 2.5) or k > 7 order by k", nil, "t ranges primary_key: 4"},
			// A bound around the ranges.
			{"select k from t where k > 1 and (k < 4 or k > 7) order by k", nil, "t ranges primary_key: 4"},
		})
	})

	t.Run("should read every row where a side of the OR has no range of the key, or a bound that a row gives", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select k from t where k < 3 or r = 1.5 order by k", nil, "t scan primary_key: 9"},
			{"select k from t where k < 3 or k > g + 5 order by k", nil, "t scan primary_key: 9"},
			{"select k from t where k < 3 or k <> 5 order by k", nil, "t scan primary_key: 9"},
		})
	})

	t.Run("should change the rows of the ranges of an OR, each once", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"update t set r = 8.5 where k > 7", nil, "t range primary_key: 4"},
			{"update t set r = 9.5 where k < 3 or k > 7", nil, "t ranges primary_key: 8"},
			{"update t set v = v + 5 where g = 1 and (v < 4 or v > 8)", nil, "t ranges t_gv: 6"},
			{"update t set k = k + 100 where k < 3 or k > 7", nil, "t ranges primary_key: 8"},
			{"delete from t where k < 4 or k > 107", nil, "t ranges primary_key: 3"},
		})
		d.same()
	})

	t.Run("should read no row that a bound around the OR leaves out, also where a side gives a value", func(t *testing.T) {
		// A row that is read divides by zero where its n is 0.
		d, h := readDuo(t, "create table t (k int primary key, g int, n int not null) strict, without rowid",
			"create index t_g on t (g desc)", "insert into t values (1, 102, 0), (2, 2, 1), (3, null, 0), (4, 7, 1)")
		checkReads(t, d, h, []readCase{
			{"select k from t where 1 / n > 0 and g < 10 and (g = 102 or g = 2) order by g desc, k", nil, "t ranges t_g: 1"},
			{"select k from t where 1 / n > 0 and g < 10 and (g in (102, 7, 2) or g is null) order by g desc, k", nil, "t ranges t_g: 2"},
			{"select k from t where 1 / n > 0 and g < 10 and (g = 102 or g > 100) order by k", nil, "t ranges t_g: 0"},
		})
	})

	t.Run("should keep the other bounds of a side whose IN has a value that is too long", func(t *testing.T) {
		h := &events{}
		d := &duo{t: t, i: newInstanceLimited(t, engine.Options{Logger: slog.New(h)}, nil, 1000), o: newOracleLimited(t, 1000)}
		for _, src := range []string{"create table t (k int primary key, v int, n int not null, s text) strict, without rowid",
			"create index t_v on t (v desc)", "insert into t values (1, 2, 1, 'a'), (2, 3, 0, 'b'), (3, null, 0, 'c')"} {
			d.run(src).ok()
		}
		for _, n := range []int{997, 998} {
			checkReads(t, d, h, []readCase{
				{"select max(v) from t where 1 / n > 0 and v < 3 and (v = 2 or (v = 1 and s in (?, 'b', 'c')))", []any{strings.Repeat("a", n)}, "t end t_v: 1"},
			})
		}
		// A row that reaches the IN fails.
		d.run("select k from t where v < 3 and (v = 1 or (v = 2 and s in (?, 'b', 'c'))) order by k", strings.Repeat("a", 998)).is(tooBig)
		d.run("select k from t where s >= 'a' and (v = 1 or v in (2) and s in (?, 'b', 'c')) order by k", strings.Repeat("a", 998)).is(tooBig)
	})

	t.Run("should not read the rows with NULL for a min of what is not NULL", func(t *testing.T) {
		d, h := readDuo(t, "create table t (k int primary key, v int, n int not null) strict, without rowid",
			"create index t_v on t (v desc)", "insert into t values (1, 2, 1), (3, null, 0)")
		checkReads(t, d, h, []readCase{
			{"select min(v) from t where 1 / n < 0 and v is not null and (v is null or v = 2) having min(v) is null", nil, "t end t_v: 1"},
			{"select max(v) from t where 1 / n < 0 and v is not null and (v is null or v = 2) having max(v) is null", nil, "t end t_v: 1"},
		})
	})

	t.Run("should test no row between more ranges than the cache reads in one sort", func(t *testing.T) {
		d, h := readDuo(t, "create table t (k int primary key, g int, n int not null) strict, without rowid",
			"create index t_g on t (g)", "insert into t values (1, 1000, 0), (2, 2, 1), (3, null, 1), (4, 5, 0), (5, 200, 1)")
		var sides []string
		for i := range core.MaxScanRanges + 1 {
			sides = append(sides, fmt.Sprint("g = ", 2*i))
		}
		checkReads(t, d, h, []readCase{
			{"select k from t where 1 / n > 0 and (g is null or " + strings.Join(sides, " or ") + ") order by n, k", nil, "t ranges t_g: 5"},
		})
	})

	t.Run("should sort the ranges of a key with more values than one statement of the cache takes", func(t *testing.T) {
		var columns, primary, pins, ones []string
		for i := range 164 {
			columns = append(columns, fmt.Sprintf("a%v int not null, p%v int not null", i, i))
			primary, ones = append(primary, fmt.Sprint("p", i)), append(ones, "1, 1")
			pins = append(pins, fmt.Sprintf("a%v = 1", i))
			if i < 163 {
				pins = append(pins, fmt.Sprintf("p%v = 1", i))
			}
		}
		var a []string
		for i := range 164 {
			a = append(a, fmt.Sprint("a", i))
		}
		d, h := readDuo(t, "create table t ("+strings.Join(columns, ", ")+", q int, primary key ("+strings.Join(primary, ", ")+")) strict, without rowid",
			"create index t_a on t ("+strings.Join(a, ", ")+")", "insert into t values ("+strings.Join(ones, ", ")+", 7)")
		var sides []string
		for i := range core.MaxScanRanges {
			sides = append(sides, fmt.Sprint("p163 = ", 2*i+1))
		}
		checkReads(t, d, h, []readCase{
			{"select q from t where " + strings.Join(pins, " and ") + " and (" + strings.Join(sides, " or ") + ") order by q, p163", nil, "t ranges t_a: 1"},
		})
	})

	t.Run("should change the rows that an OR of = of one column finds in the order of the index, as those of an IN, and those of other ranges by the primary key", func(t *testing.T) {
		for _, rows := range []string{"(0, 2, 1), (1, 1, 2), (2, 3, 9)", "(0, 2, 2), (1, 1, 1), (2, 3, 9)"} {
			for _, where := range []string{"g = 1 or g = 2", "g in (1, 2)", "g = 1 or g in (2)", "(g = 1 and u > 0) or g = 2", "g < 2 or (g > 1 and g < 3)", "u + 0 < 5 and (g = 2 or g = 1)"} {
				d, _ := readDuo(t, "create table t (k int primary key, g int not null, u int) strict, without rowid",
					"create index t_g on t (g)", "create unique index t_u on t (u)", "insert into t values "+rows)
				// It fails or not by the order alone, and the duo compares.
				d.run("update t set u = u + 1 where " + where)
			}
		}
	})
}
