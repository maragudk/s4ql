package engine_test

import "testing"

func TestEngine_ends(t *testing.T) {
	t.Run("should read one entry for a min or a max at the end of its part of a key, with NULL, ties, and no row", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select max(v) from t where g = 1", nil, "t end t_gv covering: 1"},
			// The entry with NULL comes first and is passed over.
			{"select min(v) from t where g = 1", nil, "t end t_gv covering: 1"},
			// Only NULL, and no row.
			{"select max(v) from t where g = 2", nil, "t end t_gv covering: 1"},
			{"select min(v) from t where g = ?", []any{int64(2)}, "t end t_gv covering: 1"},
			{"select max(v) from t where g = 3", nil, "t end t_gv covering: 0"},
			{"select min(v) from t where g = 3", nil, "t end t_gv covering: 0"},
			{"select min(v) from t where g = ?", []any{nil}, "t none: 0"},
			// A key that holds the column in descending order.
			{"select max(s) from t where g = 1", nil, "t end t_gs covering: 1"},
			{"select min(s) from t where g = 1", nil, "t end t_gs covering: 1"},
			// Bounds of the column itself, at values that are there and that are not.
			{"select max(v) from t where g = 1 and v < 9", nil, "t end t_gv covering: 1"},
			{"select max(v) from t where g = 1 and v <= 8", nil, "t end t_gv covering: 1"},
			{"select min(v) from t where g = 1 and v > 3", nil, "t end t_gv covering: 1"},
			{"select min(v) from t where g = 1 and v < 3", nil, "t end t_gv covering: 0"},
			{"select min(v) from t where g = 1 and v is not null", nil, "t end t_gv covering: 1"},
			{"select max(v) from t where g = 2 and v is not null", nil, "t end t_gv covering: 0"},
			{"select max(v) from t where g = 1 and v is null", nil, "t end t_gv covering: 1"},
			{"select max(v) from t where g = 1 and v = 3", nil, "t end t_gv covering: 1"},
			// The primary key, whole and after a prefix.
			{"select max(k) from t", nil, "t end primary_key: 1"},
			{"select min(k) from t where k > 3", nil, "t end primary_key: 1"},
			{"select max(k) from t where g = 1 and v = 3", nil, "t end t_gv covering: 1"},
			// An expression of the one value.
			{"select max(v) + 1 as n from t where g = 1", nil, "t end t_gv covering: 1"},
			{"select coalesce(max(v), 0) as n from t where g = 3", nil, "t end t_gv covering: 0"},
			// A having over the one row.
			{"select max(v) from t where g = 1 having max(v) > 100", nil, "t end t_gv covering: 1"},
		})
	})

	t.Run("should read on where a condition is not in the key, up to the first row that passes", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select max(v) from t where g = 1 and r < 4.5", nil, "t end t_gv: 2"},
			{"select min(v) from t where g = 1 and r > 100.0", nil, "t end t_gv: 5"},
			{"select min(v) from t where g = 1 and r = 1.5", nil, "t end t_gv: 5"},
			{"select max(k) from t where r < 1.0", nil, "t end primary_key: 5"},
		})
	})

	t.Run("should read every row for more than one aggregate, a group, and a column that no key has next", func(t *testing.T) {
		d, h := readDuo(t, readsSetUp...)
		checkReads(t, d, h, []readCase{
			{"select max(v), min(v) from t where g = 1", nil, "t search t_gv covering: 5"},
			{"select max(v), count(*) from t where g = 1", nil, "t search t_gv covering: 5"},
			{"select sum(v) from t where g = 1", nil, "t search t_gv covering: 5"},
			{"select g, max(v) from t group by g order by g", nil, "t scan t_gv covering: 9"},
			{"select max(v) from t", nil, "t scan primary_key: 9"},
			{"select max(r) from t where g = 1", nil, "t search t_gv: 5"},
			{"select max(v + 1) from t where g = 1", nil, "t search t_gv covering: 5"},
			{"select max(v) from t where g in (1, 4)", nil, "t search t_gv covering: 7"},
		})
	})

	t.Run("should take a key that looks up every condition before one that leaves a <> to the rows, and the first of two that both leave it", func(t *testing.T) {
		d, h := readDuo(t,
			"create table t (k int primary key, a int not null, b int not null) strict, without rowid",
			"create index t_ab on t (a, b)",
			"create index t_a on t (a)",
			"insert into t values (1, 1, 1), (2, 1, 2), (3, 1, 3), (4, 2, 4)",
		)
		checkReads(t, d, h, []readCase{
			{"select min(a) from t where a = 1 and k > 1", nil, "t end t_a covering: 1"},
			{"select min(a) from t where a = 1 and k <> 1", nil, "t end t_ab covering: 2"},
		})
	})
}
