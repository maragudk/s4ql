package engine

import (
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestTotalOrder(t *testing.T) {
	// table of the name with the columns a, b, c, and d, whose primary key is the columns at key.
	table := func(name string, key ...uint32) *s4qlpb.CreateTable {
		ct := s4qlpb.CreateTable_builder{Table: new(name), PrimaryKey: key}
		for _, c := range []string{"a", "b", "c", "d"} {
			ct.Columns = append(ct.Columns, s4qlpb.Column_builder{Name: new(c), Type: new(s4qlpb.Type_TYPE_INT)}.Build())
		}
		return ct.Build()
	}
	// by is an ORDER BY of the columns at the positions, ascending, or descending for a position ^p.
	by := func(positions ...int) []core.KeyColumn {
		columns := []core.KeyColumn{}
		for _, p := range positions {
			if p < 0 {
				columns = append(columns, core.KeyColumn{Position: ^p, Descending: true})
				continue
			}
			columns = append(columns, core.KeyColumn{Position: p})
		}
		return columns
	}
	limit := &Limit{Count: &Integer{Value: 1}, Offset: 42}

	t.Run("should take an ORDER BY that holds every column of the primary key, in any place and in either direction", func(t *testing.T) {
		for _, test := range []struct {
			name string
			ct   *s4qlpb.CreateTable
			by   []core.KeyColumn
		}{
			{name: "the key alone", ct: table("t", 0), by: by(0)},
			{name: "the key descending", ct: table("t", 0), by: by(^0)},
			{name: "the key after another column", ct: table("t", 0), by: by(2, 0)},
			{name: "the key between two", ct: table("t", 1), by: by(^3, 1, 2)},
			{name: "a composite key", ct: table("t", 1, 3), by: by(3, ^1)},
			{name: "a composite key beside another column", ct: table("t", 1, 3), by: by(1, 0, ^3)},
		} {
			is.NotError(t, build{r: tableOf{test.ct, nil}}.totalOrder(t.Context(), &scan{table: test.ct}, test.by, limit, nil), test.name)
		}
	})

	t.Run("should refuse a LIMIT without ORDER BY, and one whose ORDER BY lacks a column of the primary key, at the count, naming the key", func(t *testing.T) {
		for _, test := range []struct {
			name string
			ct   *s4qlpb.CreateTable
			by   []core.KeyColumn
			want string
		}{
			{name: "no ORDER BY", ct: table("t", 0), by: nil,
				want: "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key a (at offset 42)"},
			{name: "another column", ct: table("t", 0), by: by(1),
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key a (at offset 42)"},
			{name: "every other column", ct: table("u", 2), by: by(0, ^1, 3),
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of u to the ORDER BY, such as its primary key c (at offset 42)"},
			{name: "some columns of a composite key", ct: table("t", 1, 3), by: by(1, 2),
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add d to the ORDER BY, so that it holds the primary key b, d of t (at offset 42)"},
			{name: "no column of a composite key", ct: table("t", 1, 3), by: by(2, 0),
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key b, d (at offset 42)"},
			{name: "no ORDER BY of a composite key", ct: table("t", 1, 3), by: nil,
				want: "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key b, d (at offset 42)"},
		} {
			err := build{r: tableOf{test.ct, nil}}.totalOrder(t.Context(), &scan{table: test.ct}, test.by, limit, nil)
			is.Error(t, stmt.ErrNotSupported, err, test.name)
			is.Equal(t, test.want, err.Error(), test.name)
		}
	})

	t.Run("should take an ORDER BY that holds every column of a unique index without NULL, and say why another does not do", func(t *testing.T) {
		const tie, key = "s4ql: not supported: LIMIT under an ORDER BY that can tie; ", "add the columns of a unique key of t to the ORDER BY, such as its primary key k"
		for _, test := range []struct {
			name    string
			columns []string
			index   []string
			plain   bool
			by      []core.KeyColumn
			want    string
		}{
			{name: "the column", columns: []string{"k int", "a int"}, index: []string{"a"}, by: by(1)},
			{name: "the column descending, by an index that is ascending", columns: []string{"k int", "a int"}, index: []string{"a"}, by: by(^1)},
			{name: "the column after another", columns: []string{"k int", "a int", "b int?"}, index: []string{"a"}, by: by(2, 1)},
			{name: "a pair in another order", columns: []string{"k int", "a int", "b int"}, index: []string{"a", "b desc"}, by: by(2, ^1)},
			{name: "half of a pair", columns: []string{"k int", "a int", "b int"}, index: []string{"a", "b"}, by: by(1),
				want: tie + key + "; b, which with a is unique and NOT NULL, does in place of k (at offset 42)"},
			{name: "a third of three", columns: []string{"k int", "a int", "b int", "c int"}, index: []string{"a", "b", "c"}, by: by(2),
				want: tie + key + "; a, c, which with b are unique and NOT NULL, do in place of k (at offset 42)"},
			{name: "a column that takes NULL", columns: []string{"k int", "a int?"}, index: []string{"a"}, by: by(1),
				want: tie + key + "; a is unique too, but several rows can have NULL there (at offset 42)"},
			{name: "a pair of which one takes NULL", columns: []string{"k int", "a int", "b int?"}, index: []string{"a", "b"}, by: by(1, 2),
				want: tie + key + "; a, b are unique too, but several rows can have NULL there (at offset 42)"},
			{name: "a column that takes NULL, and the key", columns: []string{"k int", "a int?"}, index: []string{"a"}, by: by(1, 0)},
			{name: "an index that is not unique", columns: []string{"k int", "a int"}, index: []string{"a"}, plain: true, by: by(1),
				want: tie + key + " (at offset 42)"},
			{name: "another column", columns: []string{"k int", "a int", "b int"}, index: []string{"b"}, by: by(1),
				want: tie + key + "; b, which is unique and NOT NULL, does in place of k (at offset 42)"},
			{name: "an index with the key in it", columns: []string{"k int", "a int", "b int"}, index: []string{"b", "k"}, by: by(1),
				want: tie + key + " (at offset 42)"},
			{name: "no ORDER BY", columns: []string{"k int", "a int"}, index: []string{"a"},
				want: "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of t, such as its primary key k; a, which is unique and NOT NULL, does in place of k (at offset 42)"},
		} {
			ct := accessTable([]uint32{0}, test.columns...)
			ix := accessIndex(ct, "i", test.index...)
			ix.SetUnique(!test.plain)
			var needs []string
			err := build{r: tableOf{ct, []*s4qlpb.CreateIndex{ix}}, how: reading{ordered: &needs}}.totalOrder(t.Context(), &scan{table: ct}, test.by, limit, nil)
			if test.want != "" {
				is.Error(t, stmt.ErrNotSupported, err, test.name)
				is.Equal(t, test.want, err.Error(), test.name)
				is.Equal(t, 0, len(needs), test.name)
				continue
			}
			is.NotError(t, err, test.name)
			holdsKey := slices.ContainsFunc(test.by, func(c core.KeyColumn) bool { return c.Position == 0 })
			is.Equal(t, map[bool]string{true: "", false: "i"}[holdsKey], strings.Join(needs, ","), test.name)
		}
	})

	t.Run("should take any order and none without a LIMIT", func(t *testing.T) {
		is.NotError(t, build{}.totalOrder(t.Context(), &scan{table: table("t", 0)}, nil, nil, nil))
		is.NotError(t, build{}.totalOrder(t.Context(), &scan{table: table("t", 0)}, by(1), nil, nil))
	})

	t.Run("should refuse the first subquery whose LIMIT is not under a total order, in the order of the text, once the names are looked up", func(t *testing.T) {
		f := newFake().with("t", []string{"k", "w"}).with("u", []string{"a", "b"})
		for _, test := range []struct{ src, want string }{
			{src: "select * from t where k = (select a from u order by a limit 1)"},
			{src: "select * from t where k = (select a from u order by b)"},
			{src: "select * from t where k = (select a from u order by b limit 1)",
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of u to the ORDER BY, such as its primary key a (at offset 60)"},
			{src: "select * from t where k = (select a from u limit 0) and w = (select a from u order by b limit 1) order by w limit 1",
				want: "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of u, such as its primary key a (at offset 49)"},
			{src: "select * from t where k = (select a from u order by a limit 0) and w = (select a from u order by b limit 1) order by w limit 1",
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of u to the ORDER BY, such as its primary key a (at offset 105)"},
			{src: "select * from t where k = (select a from u order by a limit 0) order by w limit 1",
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key k (at offset 80)"},
			{src: "update t set w = 1 where k = (select a from u order by b limit 1)",
				want: "s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of u to the ORDER BY, such as its primary key a (at offset 63)"},
			{src: "delete from t where k = (select a from u limit ?)",
				want: "s4ql: not supported: LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of u, such as its primary key a (at offset 47)"},
		} {
			s, err := stmt.Check(test.src)
			is.NotError(t, err, test.src)
			args := []*s4qlpb.Value{s4qlpb.Value_builder{Integer: new(int64(1))}.Build()}[:s.Parameters()]
			var built any
			switch p := NewPlan(s).(type) {
			case *Query:
				built, err = buildQuery(t.Context(), fakeTx{f}, p, args, 1_000_000_000, expr.Env{}, reading{})
			default:
				built, err = buildSink(t.Context(), readOnly{fakeTx{f}}, p, args, bugs{}, 1_000_000_000, expr.Env{}, reading{})
			}
			if test.want == "" {
				is.NotError(t, err, test.src)
				is.True(t, built != nil, test.src)
				continue
			}
			is.Error(t, stmt.ErrNotSupported, err, test.src)
			is.Equal(t, test.want, err.Error(), test.src)
		}
	})
}
