package engine_test

import "testing"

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
}
