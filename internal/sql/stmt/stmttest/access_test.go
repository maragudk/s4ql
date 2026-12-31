package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestLiteralTerm(t *testing.T) {
	tests := []struct {
		name string
		v    any
		want stmt.Value
	}{
		{name: "should give an integer of an int64", v: int64(-3), want: stmt.Integer(-3)},
		{name: "should give a real of a float64", v: 2.5, want: stmt.Real(2.5)},
		{name: "should give a text of a string", v: "x", want: stmt.Text("x")},
		{name: "should give NULL of nil", v: nil, want: stmt.Null{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmttest.LiteralTerm(test.v).Value)
		})
	}

	t.Run("should panic for a value of another type", func(t *testing.T) {
		defer func() {
			is.True(t, recover() != nil)
		}()
		stmttest.LiteralTerm(1)
	})

	t.Run("should give a blob of a []byte", func(t *testing.T) {
		b, ok := stmttest.LiteralTerm([]byte{1, 2}).Value.(stmt.Blob)
		is.True(t, ok)
		is.EqualSlice(t, []byte{1, 2}, []byte(b))
	})

	t.Run("should give a non-nil empty blob of a nil []byte", func(t *testing.T) {
		b, ok := stmttest.LiteralTerm([]byte(nil)).Value.(stmt.Blob)
		is.True(t, ok)
		is.True(t, b != nil)
		is.Equal(t, 0, len(b))
	})
}

func TestAccessText(t *testing.T) {
	// The table t (a text, k int primary key, b real), with the index i on (a desc, b).
	columns := []stmttest.TableColumn{
		{Name: "a", Type: "TEXT", Nullable: true},
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "b", Type: "REAL", Nullable: true},
	}
	indexes := []stmttest.TableIndex{{Name: "i", Columns: []stmttest.IndexKeyColumn{{Position: 0, Descending: true}, {Position: 2}}}}

	tests := []struct {
		name     string
		a        stmttest.Access
		backward bool
		where    string
		args     []any
		order    string
	}{
		{name: "should read every row by the primary key", a: stmttest.Access{Full: true},
			order: ` order by "k"`},
		{name: "should read every row by the primary key backward", a: stmttest.Access{Full: true}, backward: true,
			order: ` order by "k" desc`},
		{name: "should read the row of a primary key", a: stmttest.Access{Get: true, Pins: []any{int64(3)}},
			where: ` where "k" = ?`, args: []any{int64(3)}, order: ` order by "k"`},
		{name: "should read no row by a test of the primary key for NULL", a: stmttest.Access{None: true},
			where: ` where "k" IS NULL`, order: ` order by "k"`},
		{name: "should read a range of the primary key, its bounds open or closed", a: stmttest.Access{Lower: int64(2), LowerOpen: true, Upper: int64(5)},
			where: ` where "k" > ? and "k" <= ?`, args: []any{int64(2), int64(5)}, order: ` order by "k"`},
		{name: "should read a range of the primary key backward, from a closed lower bound", a: stmttest.Access{Lower: int64(2)}, backward: true,
			where: ` where "k" >= ?`, args: []any{int64(2)}, order: ` order by "k" desc`},
		{name: "should read the index by its key and the primary key, a column pinned to NULL", a: stmttest.Access{Index: "i", Pins: []any{nil}, Upper: 1.5, UpperOpen: true},
			where: ` where "a" IS NULL and "b" < ?`, args: []any{1.5}, order: ` order by "a" desc, "b", "k"`},
		{name: "should read the index backward, each column in the other direction", a: stmttest.Access{Index: "i", Pins: []any{"x"}}, backward: true,
			where: ` where "a" = ?`, args: []any{"x"}, order: ` order by "a", "b" desc, "k" desc`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			where, args, order, ok := stmttest.AccessText(columns, indexes, test.a, test.backward)
			is.True(t, ok)
			is.Equal(t, test.where, where)
			is.EqualSlice(t, test.args, args)
			is.Equal(t, test.order, order)
		})
	}

	t.Run("should give false for an index that the table does not have", func(t *testing.T) {
		_, _, _, ok := stmttest.AccessText(columns, indexes, stmttest.Access{Index: "j"}, false)
		is.True(t, !ok)
		_, ok = stmttest.AccessRange(columns, indexes, stmttest.Access{Index: "j"})
		is.True(t, !ok)
	})

	t.Run("should not repeat a column of the primary key that the index holds", func(t *testing.T) {
		withKey := []stmttest.TableIndex{{Name: "i", Columns: []stmttest.IndexKeyColumn{{Position: 1, Descending: true}}}}
		key, ok := stmttest.AccessKey(columns, withKey, stmttest.Access{Index: "i"})
		is.True(t, ok)
		is.EqualSlice(t, []stmttest.IndexKeyColumn{{Position: 1, Descending: true}}, key)
	})
}

func TestAccessRange(t *testing.T) {
	columns := []stmttest.TableColumn{{Name: "a", Type: "TEXT", Nullable: true}, {Name: "k", Type: "INT", PrimaryKey: true}}

	t.Run("should give no condition for every row", func(t *testing.T) {
		guard, ok := stmttest.AccessRange(columns, nil, stmttest.Access{Full: true})
		is.True(t, ok)
		is.Equal(t, 0, len(guard))
	})

	t.Run("should give a test of the primary key for NULL for no row, and leave out the index", func(t *testing.T) {
		guard, ok := stmttest.AccessRange(columns, []stmttest.TableIndex{{Name: "i", Columns: []stmttest.IndexKeyColumn{{Position: 0}}}}, stmttest.Access{None: true, Index: "i"})
		is.True(t, ok)
		is.Equal(t, 1, len(guard))
		is.Equal(t, "k", guard[0].Column.Value)
		is.Equal(t, stmt.OpIsNull, guard[0].Operator)
	})

	t.Run("should pin the primary key for the row of a get", func(t *testing.T) {
		guard, ok := stmttest.AccessRange(columns, nil, stmttest.Access{Get: true, Pins: []any{int64(7)}})
		is.True(t, ok)
		is.Equal(t, 1, len(guard))
		is.Equal(t, stmt.OpEqual, guard[0].Operator)
		is.Equal(t, stmt.Value(stmt.Integer(7)), guard[0].Value.Value)
	})
}

func TestFlatten(t *testing.T) {
	check := func(t *testing.T, src string) stmt.Statement {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err)
		return s
	}
	key := stmt.Name{Raw: "k", Value: "k"}

	t.Run("should leave out an EXISTS of 1 in the WHERE, and test the key for NULL for one of 0", func(t *testing.T) {
		s := check(t, "select * from t where exists (select * from t) and a = 1 and exists (select * from t where a = 2) and b = 3")
		f := stmttest.Flatten(s, []stmt.Term{{Value: stmt.Integer(1)}, {Value: stmt.Integer(0)}}, key).(*stmt.Select)
		is.Equal(t, 0, len(f.Subqueries))
		is.Equal(t, 3, len(f.Where))
		is.Equal(t, "a", f.Where[0].Column.Value)
		is.Equal(t, key, f.Where[1].Column)
		is.Equal(t, stmt.OpIsNull, f.Where[1].Operator)
		is.Equal(t, "b", f.Where[2].Column.Value)
	})

	t.Run("should replace a scalar subquery by its value", func(t *testing.T) {
		s := check(t, "delete from t where a = (select a from t where k = 1)")
		f := stmttest.Flatten(s, []stmt.Term{{Value: stmt.Text("x")}}, key).(*stmt.Delete)
		is.Equal(t, 0, len(f.Subqueries))
		is.Equal(t, 1, len(f.Where))
		is.Equal(t, stmt.Value(stmt.Text("x")), f.Where[0].Value.Value)
		is.Equal(t, 0, f.Where[0].Value.Subquery)
	})

	t.Run("should flatten the WHERE of an update, and keep its SET", func(t *testing.T) {
		s := check(t, "update t set a = 1 where exists (select * from t where b = 2) and b = (select b from t where k = 1)").(*stmt.Update)
		f := stmttest.Flatten(s, []stmt.Term{{Value: stmt.Integer(1)}, {Value: stmt.Integer(5)}}, key).(*stmt.Update)
		is.Equal(t, 0, len(f.Subqueries))
		is.Equal(t, 1, len(f.Where))
		is.Equal(t, "b", f.Where[0].Column.Value)
		is.Equal(t, stmt.Value(stmt.Integer(5)), f.Where[0].Value.Value)
		is.Equal(t, 1, len(f.Set))
		is.Equal(t, 2, len(s.Where))
		is.Equal(t, 2, len(s.Subqueries))
	})

	t.Run("should replace an EXISTS of the select list by its value, and keep the statement given", func(t *testing.T) {
		s := check(t, "select a, exists (select * from t) as e from t").(*stmt.Select)
		f := stmttest.Flatten(s, []stmt.Term{{Value: stmt.Integer(0)}}, key).(*stmt.Select)
		is.Equal(t, 2, len(f.Results))
		is.Equal(t, stmt.Value(stmt.Integer(0)), f.Results[1].Value.Value)
		is.Equal(t, "e", f.Results[1].Alias.Value)
		is.Equal(t, stmt.ExprExists, s.Results[1].Value.Expression.Kind)
		is.Equal(t, 1, len(s.Subqueries))
	})
}

func TestUnnamed(t *testing.T) {
	t.Run("should mark the columns that the text does not name, which a number, a parameter, a blob, or a comment does not", func(t *testing.T) {
		for src, want := range map[string]string{
			"select 1, \"b c\" from t":                         "1 x n g",
			"select \"1\", [b c] from t -- x":                  "x n g",
			"select N from t where x = :g /* 1 */":             "1 b c g",
			"select x'aa' from t where g = 1.5":                "1 b c x n",
			"select t.* from t":                                "",
			"select count(*) from t where g * 2 > 1":           "1 b c x n",
			"select \ufeffx, 1 as `n` from t":                  "1 b c g",
			"update t set x = 1":                               "",
			"insert into u select g from t order by n limit 1": "1 b c x",
		} {
			var columns []stmttest.TableColumn
			for _, name := range []string{"1", "b c", "x", "n", "g"} {
				columns = append(columns, stmttest.TableColumn{Name: name})
			}
			var unnamed []string
			for _, c := range stmttest.Unnamed("t", columns, src) {
				if c.Unnamed {
					unnamed = append(unnamed, c.Name)
				}
			}
			is.Equal(t, want, strings.Join(unnamed, " "), src)
		}
	})
}
