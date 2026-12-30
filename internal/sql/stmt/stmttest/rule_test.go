package stmttest_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestTypeRule(t *testing.T) {
	// The table t (a text, k int primary key, b real not null, c blob), as SQLite has it.
	columns := []stmttest.TableColumn{
		{Name: "a", Type: "TEXT", Nullable: true},
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "b", Type: "REAL"},
		{Name: "c", Type: "BLOB", Nullable: true},
	}
	cases := []struct {
		src  string
		args []any
		want string
		// faults as [stmttest.Faults] gives them.
		faults string
	}{
		{src: "insert into t values ('x', 1, 1.5, x'01')", faults: "[]"},
		{src: "insert into t values (null, 1, 1.5, NULL)", faults: "[]"},
		{src: "insert into t values (?, 1, 1.5, ?)", args: []any{nil, nil}, faults: "[]"},
		{src: "insert into t (k, b) values (1, 1.5)", faults: "[]"},
		// NULL has no type, so a value of another type in another column is the rule's.
		{src: "insert into t values (null, 1, 1, null)", want: "s4ql: not supported: an integer literal for the column t.b of type REAL", faults: "[a value of another type in another column]"},
		{src: "insert into t (k, b, a) values (1, 1.5, ?)", args: []any{int64(1)}, want: "s4ql: not supported: argument 1, which is an integer, for the column t.a of type TEXT", faults: "[a value of another type in another column]"},
		// A value of another type in a column after the key, where the value of the key has the
		// type of the key: the rule looks at every column, not at the key only.
		{src: "insert into t values ('x', 2, 'c', null)", want: "s4ql: not supported: a string literal for the column t.b of type REAL", faults: "[a value of another type in another column]"},
		{src: "insert into t (k, b) values ('x', 1.5)", want: "s4ql: not supported: a string literal for the column t.k of type INT", faults: "[a value of another type in the key]"},
		// NULL, given or for a column left out, in the key or a column that does not take it: SQLite's
		// NOT NULL comes first, also before a value of another type.
		{src: "insert into t values ('x', null, 1.5, null)", faults: "[NULL in the key]"},
		{src: "insert into t values ('x', ?, 1.5, null)", args: []any{nil}, faults: "[NULL in the key]"},
		{src: "insert into t values ('x', 1, ?, null)", args: []any{nil}, faults: "[NULL in a column that does not take it]"},
		{src: "insert into t (a, b) values ('x', 1.5)", faults: "[a column without a value]"},
		{src: "insert into t (k, a) values (1, 'x')", faults: "[a column without a value]"},
		{src: "insert into t values (1, 1, null, null)", faults: "[NULL in a column that does not take it a value of another type in another column]"},
		{src: "insert into t (k, a, c) values (null, 1, 'y')", faults: "[a column without a value NULL in the key a value of another type in another column a value of another type in another column]"},
		// SQLite's errors of the names and the number of values come first.
		{src: "insert into t (x) values (null)", faults: "[a column that the table does not have]"},
		{src: "insert into t values (null)", faults: "[the wrong number of values]"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			insert := s.(*stmt.Insert)
			is.Equal(t, c.want, stmttest.TypeRule("t", columns, insert, c.args))
			is.Equal(t, c.faults, fmt.Sprint(stmttest.Faults(columns, insert, c.args)))
		})
	}

	t.Run("should give the cases of NULL that an insert reaches", func(t *testing.T) {
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{src: "insert into t values ('x', 1, 1.5, x'01')", want: "[]"},
			{src: "insert into t values (null, 1, 1.5, ?)", args: []any{nil}, want: "[NULL literal into a column that takes NULL NULL argument into a column that takes NULL]"},
			{src: "insert into t (k, b) values (1, 1.5)", want: "[insert that leaves out a column that takes NULL]"},
			{src: "insert into t (b, k, c) values (?, null, x'01')", args: []any{nil}, want: "[NULL argument into a column that does not take NULL NULL literal into the key insert that leaves out a column that takes NULL]"},
			{src: "insert into t values (null, 1, 1, x'01')", want: "[NULL literal into a column that takes NULL insert of NULL beside a value of another type]"},
			{src: "insert into t values (1, 1, null, x'01')", want: "[NULL literal into a column that does not take NULL insert of NULL beside a value of another type]"},
			// SQLite's errors of the names and the number of values come first, and so does the error of
			// the number of arguments.
			{src: "insert into t (x) values (null)", want: "[]"},
			{src: "insert into t values (null)", want: "[]"},
			{src: "insert into t values (?, 1, 1.5, null)", want: "[]"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, c.want, fmt.Sprint(stmttest.NullCases(columns, s.(*stmt.Insert), c.args)), c.src)
		}
	})

	t.Run("should take NULL for no other type than any column, as a literal and as a nil argument", func(t *testing.T) {
		s, err := stmt.Check("insert into t values (null, ?)")
		is.NotError(t, err)
		insert := s.(*stmt.Insert)
		kind, _ := stmttest.ValueKind(insert.Values[0], nil)
		is.Equal(t, "null", kind)
		kind, _ = stmttest.ValueKind(insert.Values[1], []any{nil})
		is.Equal(t, "null", kind)
		kind, _ = stmttest.ValueKind(insert.Values[1], []any{[]byte(nil)})
		is.Equal(t, "blob", kind)
	})
}

func TestDefaultCases(t *testing.T) {
	// The table t (k int primary key default 7, a text default 'x', b real not null default -0.0,
	// c blob default null, d int not null default NULL, e text not null default '<long>', f int), as
	// SQLite has it.
	long := "'" + strings.Repeat("l", stmttest.LongDefault) + "'"
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true, Default: "7"},
		{Name: "a", Type: "TEXT", Nullable: true, Default: "'x'"},
		{Name: "b", Type: "REAL", Default: "-0.0"},
		{Name: "c", Type: "BLOB", Nullable: true, Default: "null"},
		{Name: "d", Type: "INT", Default: "NULL"},
		{Name: "e", Type: "TEXT", Default: long},
		{Name: "f", Type: "INT", Nullable: true},
	}
	for _, c := range []struct {
		src    string
		args   []any
		rule   string
		faults string
		cases  string
		nulls  string
	}{
		{src: "insert into t (d) values (1)", faults: "[]",
			cases: "[insert that leaves out the key with a default insert that leaves out a column with a default of text insert that leaves out a column with a default of real insert that leaves out a column that takes NULL with DEFAULT NULL insert that leaves out a column with a default of text insert that leaves out a column with a long default]",
			nulls: "[insert that leaves out a column that takes NULL]"},
		{src: "insert into t (k, a, b, c, d, e, f) values (1, null, ?, null, 1, 'e', 2)", args: []any{nil}, faults: "[NULL in a column that does not take it]",
			cases: "[NULL given for a column with a default, which takes NULL NULL given for a column with a default, which does not take NULL]",
			nulls: "[NULL literal into a column that takes NULL NULL argument into a column that does not take NULL NULL literal into a column that takes NULL]"},
		// A default NULL in a column that does not take NULL is SQLite's NOT NULL, before a value of
		// another type.
		{src: "insert into t (k, f) values (1, 'x')", faults: "[a column without a value a value of another type in another column]",
			cases: "[insert that leaves out a column with a default of text insert that leaves out a column with a default of real insert that leaves out a column that takes NULL with DEFAULT NULL insert that leaves out a column that does not take NULL with DEFAULT NULL insert that leaves out a column with a default of text insert that leaves out a column with a long default]",
			nulls: "[insert that leaves out a column that takes NULL]"},
		// A default of the type of its column is never refused for its type.
		{src: "insert into t (d, f) values (1, 'x')", rule: "s4ql: not supported: a string literal for the column t.f of type INT", faults: "[a value of another type in another column]",
			cases: "[insert that leaves out the key with a default insert that leaves out a column with a default of text insert that leaves out a column with a default of real insert that leaves out a column that takes NULL with DEFAULT NULL insert that leaves out a column with a default of text insert that leaves out a column with a long default]",
			nulls: "[insert that leaves out a column that takes NULL]"},
		{src: "insert into t (k, d, f) values (?, 1, 2)", args: []any{nil}, faults: "[NULL in the key]",
			cases: "[NULL given for a column with a default, which does not take NULL insert that leaves out a column with a default of text insert that leaves out a column with a default of real insert that leaves out a column that takes NULL with DEFAULT NULL insert that leaves out a column with a default of text insert that leaves out a column with a long default]",
			nulls: "[NULL argument into the key insert that leaves out a column that takes NULL]"},
		{src: "insert into t values (1, 'a', 1.5, x'00', 2, 'e', 3)", faults: "[]", cases: "[]", nulls: "[]"},
		// SQLite's errors of the names and the number of values come first, and so does the error of
		// the number of arguments.
		{src: "insert into t (x) values (1)", faults: "[a column that the table does not have]", cases: "[]", nulls: "[]"},
		{src: "insert into t (d) values (1, 2)", faults: "[the wrong number of values]", cases: "[]", nulls: "[]"},
		{src: "insert into t (d) values (?)", faults: "[]", cases: "[]", nulls: "[]"},
	} {
		s, err := stmt.Check(c.src)
		is.NotError(t, err)
		insert := s.(*stmt.Insert)
		is.Equal(t, c.rule, stmttest.TypeRule("t", columns, insert, c.args), c.src)
		is.Equal(t, c.faults, fmt.Sprint(stmttest.Faults(columns, insert, c.args)), c.src)
		is.Equal(t, c.cases, fmt.Sprint(stmttest.DefaultCases(columns, insert, c.args)), c.src)
		is.Equal(t, c.nulls, fmt.Sprint(stmttest.NullCases(columns, insert, c.args)), c.src)
	}

	t.Run("should call a default long from LongDefault bytes of its literal", func(t *testing.T) {
		s, err := stmt.Check("insert into t (k) values (1)")
		is.NotError(t, err)
		for _, n := range []int{stmttest.LongDefault - 1, stmttest.LongDefault} {
			columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: "BLOB", Nullable: true, Default: "x'" + strings.Repeat("0", n-3) + "'"}}
			cases := stmttest.DefaultCases(columns, s.(*stmt.Insert), nil)
			is.Equal(t, n >= stmttest.LongDefault, slices.Contains(cases, "insert that leaves out a column with a long default"), fmt.Sprint(n))
		}
	})
}

func TestLeavesOutIndexed(t *testing.T) {
	// The table t (k int primary key, a text default 'x', b real, c blob default null), as SQLite has
	// it, with the indexes i on (b, a) and j on (c).
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "a", Type: "TEXT", Nullable: true, Default: "'x'"},
		{Name: "b", Type: "REAL", Nullable: true},
		{Name: "c", Type: "BLOB", Nullable: true, Default: "null"},
	}
	i := stmttest.TableIndex{Name: "i", Columns: []stmttest.IndexKeyColumn{{Position: 2}, {Position: 1, Descending: true}}}
	j := stmttest.TableIndex{Name: "j", Columns: []stmttest.IndexKeyColumn{{Position: 3}}}
	tests := []struct {
		name    string
		src     string
		indexes []stmttest.TableIndex
		want    bool
	}{
		{name: "should report a column with a default that the insert leaves out and an index holds", src: "insert into t (k, b) values (1, 2.5)", indexes: []stmttest.TableIndex{i}, want: true},
		{name: "should report DEFAULT NULL as a default", src: "insert into t (k, a) values (1, 'y')", indexes: []stmttest.TableIndex{i, j}, want: true},
		{name: "should not report a column with a default that the insert gives", src: "insert into t (k, a) values (1, 'y')", indexes: []stmttest.TableIndex{i}},
		{name: "should not report a column with a default that no index holds", src: "insert into t (k, b, c) values (1, 2.5, x'00')", indexes: []stmttest.TableIndex{j}},
		{name: "should not report a column without a default that an index holds", src: "insert into t (k, a, c) values (1, 'y', x'00')", indexes: []stmttest.TableIndex{i, j}},
		{name: "should not report a table without indexes", src: "insert into t (k) values (1)"},
		{name: "should not report a position of an index that is no column", src: "insert into t (k) values (1)",
			indexes: []stmttest.TableIndex{{Name: "x", Columns: []stmttest.IndexKeyColumn{{Position: -1}, {Position: -2}, {Position: 4}}}}},
		{name: "should not report an insert without a list, which leaves out nothing", src: "insert into t values (1, 'y', 2.5, x'00')", indexes: []stmttest.TableIndex{i, j}},
		{name: "should not report an insert that SQLite refuses for its names", src: "insert into t (k, z) values (1, 2)", indexes: []stmttest.TableIndex{i, j}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, test.want, stmttest.LeavesOutIndexed(columns, test.indexes, s.(*stmt.Insert)))
		})
	}
}

func TestConditionRule(t *testing.T) {
	// The table t (a text, k int primary key, b real not null, c blob), as SQLite has it.
	columns := []stmttest.TableColumn{
		{Name: "a", Type: "TEXT", Nullable: true},
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "b", Type: "REAL"},
		{Name: "c", Type: "BLOB", Nullable: true},
	}
	cases := []struct {
		src     string
		args    []any
		want    string
		missing string
	}{
		{src: "select * from t where a = 'x' and k > 1 and b <= 1.5 and c != x'01'"},
		{src: "select * from t where a is null and k = ? and c = ?", args: []any{int64(1), nil}},
		{src: "select * from t where a = null and k = null and b = null"},
		// The first condition of another type, in the order of the text.
		{src: "select * from t where K = 1.0 and a = 1", want: "s4ql: not supported: a real literal compared with the column t.k of type INT"},
		{src: "select * from t where a is null and b > 1 and k = 'x'", want: "s4ql: not supported: an integer literal compared with the column t.b of type REAL"},
		{src: "select * from t where k = 1 and c = ? and a = ?", args: []any{"x", 1.5}, want: "s4ql: not supported: argument 1, which is text, compared with the column t.c of type BLOB"},
		// SQLite's errors of the names come first, and another number of arguments.
		{src: "select x from t where k = 'x'", missing: "x"},
		{src: "select * from t where k = 'x' and x = 1", missing: "x"},
		{src: "select * from t where x is null and y is null and k = 'x'", missing: "y"},
		{src: "select * from t where x is null and k = 'x' and y = 1", missing: "x"},
		{src: "select a, y from t where x = 1", missing: "y"},
		{src: "select * from t where k = ?", args: []any{"x", "y"}},
		// The terms of the ORDER BY come last: a number is one of a result column, and a name can be an alias.
		{src: "select * from t where k = 'x' order by 2, a", want: "s4ql: not supported: a string literal compared with the column t.k of type INT"},
		{src: "select a, * from t where k = 'x' order by 5", want: "s4ql: not supported: a string literal compared with the column t.k of type INT"},
		{src: "select k as x from t where k = 'x' order by x", want: "s4ql: not supported: a string literal compared with the column t.k of type INT"},
		{src: "select a, count(*) from t where k = 'x' group by a order by count(*) + 1, a", want: "s4ql: not supported: a string literal compared with the column t.k of type INT"},
		{src: "select a, count(*) from t where k = 'x' group by a order by a, count(y) + 1", missing: "y"},
		{src: "select * from t where k = 'x' order by 5", missing: "5"},
		{src: "select a, * from t where k = 'x' order by 6", missing: "6"},
		{src: "select a, b from t where k = 'x' order by 3", missing: "3"},
		{src: "select a, b from t where k = 'x' order by 2", want: "s4ql: not supported: a string literal compared with the column t.k of type INT"},
		{src: "select * from t where k = 'x' order by k, y", missing: "y"},
		{src: "select * from t where k = 'x' order by 5, y", missing: "y"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			sel := s.(*stmt.Select)
			is.Equal(t, c.want, stmttest.ConditionRule("t", columns, sel, c.args))
			name, status := stmttest.MissingColumn(columns, sel)
			is.Equal(t, c.missing != "", status == stmttest.NameMissing)
			is.Equal(t, c.missing, name.Value)
		})
	}
}

func TestHasExpression(t *testing.T) {
	columns := []stmttest.TableColumn{
		{Name: "a", Type: "TEXT", Nullable: true},
		{Name: "k", Type: "INT", PrimaryKey: true},
	}
	for src, want := range map[string]bool{
		"select * from t where k = a":                                 true,
		"select * from t where k + 1 = 2":                             true,
		"select * from t where 2 = -k":                                true,
		"select * from t where k = 1 + ?":                             true,
		"select * from t where k = (select k from t where k * 2 = 2)": true,
		"update t set k = a":                                          true,
		"update t set a = 'x' where k - 1 = 0":                        true,
		"delete from t where k / 2 = 1":                               true,
		"select * from t where lower(a) = 'x'":                        true,
		"update t set a = 'x' || a":                                   true,
		"delete from t where hex(?) = a":                              true,
		"select * from t where k = 1 and a is null":                   false,
		"select * from t where k = (select k from t where a = 'x')":   false,
		"update t set a = 'x' where k = ?":                            false,
		"delete from t where k = 1":                                   false,
		"insert into t values ('x', 1)":                               false,
	} {
		t.Run(src, func(t *testing.T) {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, want, stmttest.HasExpression(s))
			sel, ok := s.(*stmt.Select)
			if !want || !ok || sel.Subqueries != nil {
				// The expression of a subquery is in the WHERE of the subquery.
				return
			}
			// The rules give no model for one, and panic, with a message that names it, where a caller
			// passes one, as a fuzz test of the driver check did with `where v1 = s1`.
			_, chosen := stmttest.ChosenAccess(columns, nil, sel, []any{int64(1)}[:sel.Parameters()])
			is.True(t, !chosen)
			is.Equal(t, "", stmttest.KeyAccess(columns, sel, []any{int64(1)}[:sel.Parameters()]))
			defer func() {
				is.True(t, strings.Contains(fmt.Sprint(recover()), "see ArithmeticRefusals"))
			}()
			stmttest.WhereRule("t", columns, sel.Where, []any{int64(1)}[:sel.Parameters()])
		})
	}
}

func TestExpressionText(t *testing.T) {
	t.Run("should write every operator in parentheses and every call with its argument, with a ? for each literal and parameter", func(t *testing.T) {
		s, err := stmt.Check("update t set a = 'm_' || lower(hex(?)) || (a || 'x')")
		is.NotError(t, err)
		text, args := stmttest.ExpressionText(s.(*stmt.Update).Set[0].Value.Expression, []any{"y"})
		is.Equal(t, `((? || lower(hex(?))) || ("a" || ?))`, text)
		is.Equal(t, fmt.Sprint([]any{"m_", "y", "x"}), fmt.Sprint(args))
	})

	t.Run("should write IN and NOT IN of a list in parentheses, with each element", func(t *testing.T) {
		s, err := stmt.Check("select a + 1 in (2, ?, a), 'x' not in (null) from t")
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		text, args := stmttest.ExpressionText(sel.Results[0].Value.Expression, []any{int64(5)})
		is.Equal(t, `(("a" + ?) IN (?, ?, "a"))`, text)
		is.Equal(t, fmt.Sprint([]any{int64(1), int64(2), int64(5)}), fmt.Sprint(args))
		text, args = stmttest.ExpressionText(sel.Results[1].Value.Expression, []any{int64(5)})
		is.Equal(t, `(? NOT IN (?))`, text)
		is.Equal(t, fmt.Sprint([]any{"x", nil}), fmt.Sprint(args))
	})
}

func TestFoundQuery_in(t *testing.T) {
	t.Run("should write a condition of IN and NOT IN of a list with each element", func(t *testing.T) {
		s, err := stmt.Check("select * from t where a in (?, 2) and a * 2 not in (a, null)")
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		text, args := stmttest.FoundQuery(sel.Table, sel.Where, nil, []any{int64(7)})
		is.Equal(t, `select 1 from "t" where "a" IN (?, ?) and ("a" * ?) NOT IN ("a", ?) limit 1`, text)
		is.Equal(t, fmt.Sprint([]any{int64(7), int64(2), int64(2), nil}), fmt.Sprint(args))
	})
}

func TestSelectOf_in(t *testing.T) {
	tests := []struct {
		src      string
		args     []any
		want     string
		wantArgs []any
	}{
		{"update t set a = ? where k in (?, ?)", []any{int64(1), int64(2), int64(3)}, `select * from "t" where "k" IN (?, ?)`, []any{int64(2), int64(3)}},
		{"update t set a = ?, b = ? + 1 where k in (?, ?, ?)", []any{int64(1), int64(2), int64(3), int64(4), int64(5)}, `select * from "t" where "k" IN (?, ?, ?)`, []any{int64(3), int64(4), int64(5)}},
		{"update t set a = ? where k + ? not in (?, k * ?) and b = ?", []any{int64(1), int64(2), int64(3), int64(4), int64(5)}, `select * from "t" where ("k" + ?) NOT IN (?, ("k" * ?)) and "b" = ?`, []any{int64(2), int64(3), int64(4), int64(5)}},
		{"delete from t where k in (?, ?)", []any{int64(1), int64(2)}, `select * from "t" where "k" IN (?, ?)`, []any{int64(1), int64(2)}},
		// The select list of the select of EXISTS, which the WHERE holds, though it is never computed.
		{"update t set a = ? where exists (select -? from u where k = ?)", []any{int64(1), int64(2), int64(3)}, `select * from "t" where exists (select -(?) from "u" where "k" = ?)`, []any{int64(2), int64(3)}},
	}
	for _, test := range tests {
		t.Run("should renumber the parameters of the WHERE, the elements of IN among them, after those of SET: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			sel, args := stmttest.SelectOf(s, test.args)
			text, textArgs := stmttest.SelectText(sel, args, "")
			is.Equal(t, test.want, text)
			is.Equal(t, fmt.Sprint(test.wantArgs), fmt.Sprint(textArgs))
		})
	}
}

func TestWhereRule_in(t *testing.T) {
	columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "s", Type: "TEXT", Nullable: true}}

	t.Run("should refuse the first element of another type than the column, as the comparison with it", func(t *testing.T) {
		s, err := stmt.Check("select * from t where k in (1, ?, null) and s not in ('a', 2)")
		is.NotError(t, err)
		where := s.(*stmt.Select).Where
		is.Equal(t, "", stmttest.WhereRule("t", columns, where[:1], []any{int64(2)}))
		is.Equal(t, "s4ql: not supported: argument 1, which is text, compared with the column t.k of type INT", stmttest.WhereRule("t", columns, where, []any{"2"}))
		is.Equal(t, "s4ql: not supported: an integer literal compared with the column t.s of type TEXT", stmttest.WhereRule("t", columns, where, []any{int64(2)}))
	})
}

func TestArithmeticSites_in(t *testing.T) {
	t.Run("should give the side that IN tests and each element with an operator as sites of its condition", func(t *testing.T) {
		s, err := stmt.Check("select * from t where k > 0 and k + 1 in (2, k * 2, ?, -k)")
		is.NotError(t, err)
		var got []string
		for _, site := range stmttest.ArithmeticSites(s) {
			text, _ := stmttest.ExpressionText(site.Root, nil)
			got = append(got, fmt.Sprint(site.Where, " ", text))
		}
		is.Equal(t, `[1 ("k" + ?) 1 ("k" * ?) 1 -("k")]`, fmt.Sprint(got))
	})
}

func TestSelectListRefusals_in(t *testing.T) {
	columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "r", Type: "REAL", Nullable: true}, {Name: "s", Type: "TEXT", Nullable: true}}
	columnsOf := func(string) (string, []stmttest.TableColumn) { return "t", columns }

	tests := []struct {
		src  string
		args []any
		want []string
	}{
		{"select k in (1, ?, null) from t", []any{int64(2)}, nil},
		{"select k in (1, r, 2.5) from t", nil, []string{"s4ql: not supported: an integer compared with a real (at offset 7)"}},
		{"select s not in ('a', ?) from t", []any{int64(1)}, []string{"s4ql: not supported: text compared with an integer (at offset 7)"}},
		{"select null in (k, s) from t", nil, nil},
		{"select k in (1, lower(k)) from t", nil, []string{"s4ql: not supported: column of type INT in a call of lower (at offset 22)"}},
	}
	for _, test := range tests {
		t.Run("should refuse an element whose sort does not meet the side's, first in the text: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, fmt.Sprint(test.want), fmt.Sprint(stmttest.SelectListRefusals("t", columns, s, test.args, columnsOf)))
		})
	}
}

func TestBoundValue(t *testing.T) {
	args := []any{int64(7), "bound", nil}

	tests := []struct {
		name string
		term stmt.Term
		want any
	}{
		{name: "should convert integer literal to int64", term: stmt.Term{Value: stmt.Integer(42)}, want: int64(42)},
		{name: "should convert real literal to float64", term: stmt.Term{Value: stmt.Real(1.5)}, want: float64(1.5)},
		{name: "should convert text literal to string", term: stmt.Term{Value: stmt.Text("hello")}, want: "hello"},
		{name: "should convert blob literal to byte slice", term: stmt.Term{Value: stmt.Blob{1, 2}}, want: []byte{1, 2}},
		{name: "should convert null literal to nil", term: stmt.Term{Value: stmt.Null{}}, want: nil},
		{name: "should look up first parameter in args", term: stmt.Term{Parameter: 1}, want: int64(7)},
		{name: "should look up later parameter in args", term: stmt.Term{Parameter: 2}, want: "bound"},
		{name: "should return nil for nil parameter argument", term: stmt.Term{Parameter: 3}, want: nil},
		{name: "should return nil for zero term without panicking", term: stmt.Term{}, want: nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := stmttest.BoundValue(test.term, args)
			if want, ok := test.want.([]byte); ok {
				b, isBytes := got.([]byte)
				is.True(t, isBytes)
				is.EqualSlice(t, want, b)
				return
			}
			is.Equal(t, test.want, got)
		})
	}

	panics := []struct {
		name string
		term stmt.Term
		want string
	}{
		{name: "should panic for subquery term instead of returning nil", term: stmt.Term{Subquery: 1}, want: "stmttest.BoundValue of the term of subquery 1, which has no value of its own"},
		{
			name: "should panic for expression term instead of returning nil",
			term: stmt.Term{Expression: stmt.Expression{Kind: stmt.ExprColumn, Column: stmt.Name{Raw: "b"}}},
			want: "stmttest.BoundValue of the term of an expression, which has no value of its own",
		},
	}

	for _, test := range panics {
		t.Run(test.name, func(t *testing.T) {
			defer func() {
				is.Equal(t, any(test.want), recover())
			}()
			got := stmttest.BoundValue(test.term, args)
			t.Errorf("BoundValue returned %#v, want a panic", got)
		})
	}
}

func TestUpdateRule(t *testing.T) {
	// The table t (a text, k int primary key, b real not null, c blob), as SQLite has it.
	columns := []stmttest.TableColumn{
		{Name: "a", Type: "TEXT", Nullable: true},
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "b", Type: "REAL"},
		{Name: "c", Type: "BLOB", Nullable: true},
	}
	cases := []struct {
		src  string
		args []any
		want string
	}{
		{src: "update t set a = 'x', b = 1.5, c = ?, k = 1 where k > 1", args: []any{nil}},
		{src: "update t set b = 1", want: "s4ql: not supported: an integer literal for the column t.b of type REAL"},
		// The first column of SET in the order of the table, and SET before the conditions.
		{src: "update t set c = 'x', a = 1", want: "s4ql: not supported: an integer literal for the column t.a of type TEXT"},
		{src: "update t set a = ? where k = ?", args: []any{int64(1), "x"}, want: "s4ql: not supported: argument 1, which is an integer, for the column t.a of type TEXT"},
		{src: "update t set a = ? where k = ?", args: []any{"y", "x"}, want: "s4ql: not supported: argument 2, which is text, compared with the column t.k of type INT"},
		// A refusal comes before NULL in a column that does not take it, whether the update finds a row
		// or not.
		{src: "update t set b = null, a = 1 where k = 1", want: "s4ql: not supported: an integer literal for the column t.a of type TEXT"},
		{src: "update t set k = ?, a = 1", args: []any{nil}, want: "s4ql: not supported: an integer literal for the column t.a of type TEXT"},
		{src: "update t set b = null, a = 'x' where k = 1"},
		{src: "update t set a = null, c = 1", want: "s4ql: not supported: an integer literal for the column t.c of type BLOB"},
		{src: "update t set b = null where k = 'x'", want: "s4ql: not supported: a string literal compared with the column t.k of type INT"},
		// SQLite's errors of the names come first, those of SET before those of WHERE, and another
		// number of arguments.
		{src: "update t set x = 1, a = 1"},
		{src: "update t set a = 1 where x = 1"},
		{src: "update t set a = 1 where k = 'x' and x = 1"},
		{src: "update t set a = ?", args: []any{int64(1), int64(2)}},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, c.want, stmttest.UpdateRule("t", columns, s.(*stmt.Update), c.args))
		})
	}

	t.Run("should give the rule of a delete as of a select with its WHERE", func(t *testing.T) {
		for src, want := range map[string]string{
			"delete from t":                         "",
			"delete from t where k = 1 and a = 1":   "s4ql: not supported: an integer literal compared with the column t.a of type TEXT",
			"delete from t where k = 1.5 and x = 1": "",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			is.Equal(t, want, stmttest.DeleteRule("t", columns, s.(*stmt.Delete), nil), src)
		}
	})

	t.Run("should give a query of the conditions, with the literals and the arguments bound in order", func(t *testing.T) {
		s, err := stmt.Check(`update t set a = ? where k >= ? and "A""b" is not null and b < 1.5 and c = x'01' and a != 'x' and a = null and k <= ?`)
		is.NotError(t, err)
		u := s.(*stmt.Update)
		src, bound := stmttest.FoundQuery(u.Table, u.Where, nil, []any{"s", int64(1), int64(9)})
		is.Equal(t, `select 1 from "t" where "k" >= ? and "A""b" IS NOT NULL and "b" < ? and "c" = ? and "a" != ? and "a" = ? and "k" <= ? limit 1`, src)
		is.Equal(t, `[1 1.5 [1] x <nil> 9]`, fmt.Sprint(bound))
		src, bound = stmttest.FoundQuery(u.Table, nil, nil, nil)
		is.Equal(t, `select 1 from "t" limit 1`, src)
		is.Equal(t, 0, len(bound))
	})

	t.Run("should write a condition with its value on the left so, with the operator as the text writes it, and bind the values in the order of the text", func(t *testing.T) {
		s, err := stmt.Check(`select * from t where ? < k and a = ? and 1.5 >= b and x'01' <> c and null = a`)
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		src, bound := stmttest.SelectText(sel, []any{int64(1), "x"}, " order by k")
		is.Equal(t, `select * from "t" where ? < "k" and "a" = ? and ? >= "b" and ? != "c" and ? = "a" order by k`, src)
		is.Equal(t, `[1 x 1.5 [1] <nil>]`, fmt.Sprint(bound))
	})

	t.Run("should write an OR in parentheses, and a condition between values with the value that it tests", func(t *testing.T) {
		s, err := stmt.Check(`select * from t where (? > 'a' or a = ? and (k = 1 or 2 < 7)) and 3 in (4, ?)`)
		is.NotError(t, err)
		src, bound := stmttest.SelectText(s.(*stmt.Select), []any{"x", int64(5), int64(6)}, "")
		is.Equal(t, `select * from "t" where (? > ? or "a" = ? and ("k" = ? or ? < ?)) and ? IN (?, ?)`, src)
		is.Equal(t, `[x a 5 1 2 7 3 4 6]`, fmt.Sprint(bound))
	})

	t.Run("should write a scalar subquery with its ORDER BY and its LIMIT, on either side, and bind its values where the text has them", func(t *testing.T) {
		s, err := stmt.Check(`update t set a = ? where k = ? and k = (select * from u where v > ? order by w desc, x limit ?) and (select v from "U" limit 0) <= a and b = 1.5`)
		is.NotError(t, err)
		sel, args := stmttest.SelectOf(s, []any{"s", int64(1), int64(2), int64(3)})
		src, bound := stmttest.SelectText(sel, args, "")
		is.Equal(t, `select * from "t" where "k" = ? and "k" = (select * from "u" where "v" > ? order by "w" desc, "x" limit ?) and (select "v" from "U" limit 0) <= "a" and "b" = ?`, src)
		is.Equal(t, `[1 2 3 1.5]`, fmt.Sprint(bound))
		found, bound := stmttest.FoundQuery(sel.Table, sel.Where, sel.Subqueries, args)
		is.Equal(t, `select 1 from "t" where "k" = ? and "k" = (select * from "u" where "v" > ? order by "w" desc, "x" limit ?) and (select "v" from "U" limit 0) <= "a" and "b" = ? limit 1`, found)
		is.Equal(t, `[1 2 3 1.5]`, fmt.Sprint(bound))
	})
}

func TestWhereCases(t *testing.T) {
	// The table t (a text, k int primary key, b real not null), as SQLite has it.
	columns := []stmttest.TableColumn{
		{Name: "a", Type: "TEXT", Nullable: true},
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "b", Type: "REAL"},
	}
	cases := []struct {
		src  string
		args []any
		// want is what [stmttest.WhereCases] gives, and access what [stmttest.KeyAccess] gives.
		want, access string
	}{
		{src: "select * from t"},
		{src: "select * from t where k = 1 and a < 'x'", want: "[= on the key comparison with literal integer < on another column comparison with literal text WHERE that reads a get of one key]", access: "a get of one key"},
		{src: "select * from t where k == ? and k > 2", args: []any{int64(1)}, want: "[= on the key comparison with argument int64 > on the key comparison with literal integer WHERE that tests a column more than once WHERE that reads a get of one key]", access: "a get of one key"},
		{src: "select * from t where k >= 1", want: "[>= on the key comparison with literal integer WHERE that reads a scan from a lower bound]", access: "a scan from a lower bound"},
		{src: "select * from t where k < ? and b > -0.0", args: []any{int64(1)}, want: "[< on the key comparison with argument int64 > on another column comparison with literal real -0.0 WHERE that reads a scan to an upper bound]", access: "a scan to an upper bound"},
		{src: "select * from t where k > 1 and k <= 5 and k > 3", want: "[> on the key comparison with literal integer <= on the key comparison with literal integer > on the key comparison with literal integer WHERE that tests a column more than once WHERE that reads a scan between two bounds]", access: "a scan between two bounds"},
		// Two bounds at one value: the open one is the tighter, and with it no key is within them. > and
		// <= with one value contradict each other.
		{src: "select * from t where k >= 3 and k > 3 and k <= 3", want: "[>= on the key comparison with literal integer > on the key comparison with literal integer <= on the key comparison with literal integer WHERE that tests a column more than once WHERE with contradicting conditions WHERE that reads a scan between two bounds that hold no key]", access: "a scan between two bounds that hold no key"},
		{src: "select * from t where k <= 3 and k < 3 and k >= 3", want: "[<= on the key comparison with literal integer < on the key comparison with literal integer >= on the key comparison with literal integer WHERE that tests a column more than once WHERE with contradicting conditions WHERE that reads a scan between two bounds that hold no key]", access: "a scan between two bounds that hold no key"},
		{src: "select * from t where k > 4 and k < 2", want: "[> on the key comparison with literal integer < on the key comparison with literal integer WHERE that tests a column more than once WHERE that reads a scan between two bounds that hold no key]", access: "a scan between two bounds that hold no key"},
		{src: "select * from t where k >= 3 and k <= 3", want: "[>= on the key comparison with literal integer <= on the key comparison with literal integer WHERE that tests a column more than once WHERE that reads a scan between two bounds]", access: "a scan between two bounds"},
		{src: "select * from t where k < 3 and k >= 3", want: "[< on the key comparison with literal integer >= on the key comparison with literal integer WHERE that tests a column more than once WHERE with contradicting conditions WHERE that reads a scan between two bounds that hold no key]", access: "a scan between two bounds that hold no key"},
		{src: "select * from t where a is null and a is not null", want: "[IS NULL on another column IS NOT NULL on another column WHERE that tests a column more than once WHERE with contradicting conditions WHERE that reads a scan of every row]", access: "a scan of every row"},
		// SQLite's error of a column of ORDER BY that the table does not have comes before the rule of
		// the type of a value, and a real and an integer of the key compare by their value.
		{src: "select * from t where k > 1.0 and ? >= k order by x", args: []any{int64(1)}, want: "[> on the key comparison with literal real <= on the key comparison with argument int64 WHERE that tests a column more than once WHERE with contradicting conditions WHERE that reads ]"},
		{src: "select * from t where k < 9007199254740993 and k >= 9007199254740992.0 order by x", want: "[< on the key comparison with literal integer >= on the key comparison with literal real WHERE that tests a column more than once WHERE that reads ]"},
		{src: "select * from t where b != 1.5 and k is not null", want: "[!= on another column comparison with literal real IS NOT NULL on the key WHERE that reads a scan of every row]", access: "a scan of every row"},
		// A comparison with NULL, and IS NULL of the key, are never true.
		{src: "select * from t where k > 1 and a = ?", args: []any{nil}, want: "[> on the key comparison with literal integer = on another column comparison with argument nil WHERE that reads no row]", access: "no row"},
		{src: "select * from t where b = null and b != null", want: "[= on another column comparison with literal null != on another column comparison with literal null WHERE that tests a column more than once WHERE that reads no row]", access: "no row"},
		{src: "select * from t where k is null", want: "[IS NULL on the key WHERE that reads no row]", access: "no row"},
		// A value of another type, and the columns that the table does not have.
		{src: "select * from t where k = 1 and b = 1", want: "[= on the key comparison with literal integer = on another column comparison with literal integer WHERE with a value of another type]"},
		{src: "select * from t where x = 1", want: "[WHERE with a column that the table does not have in a comparison, alone]"},
		{src: `select * from t where "x" is null and k = 1`, want: "[WHERE with a column that the table does not have under IS NULL or IS NOT NULL, before other conditions WHERE with a column in double quotes that the table does not have]"},
		{src: "select * from t where k = 1 and x = 1", want: "[WHERE with a column that the table does not have in a comparison, after other conditions]"},
		// SQLite's error of the select list comes first, and another number of arguments.
		{src: "select x from t where y = 1"},
		{src: "select * from t where k = ?"},
		// A value on the left is the comparison turned round.
		{src: "select * from t where 1 <= k and 'x' > a", want: "[>= on the key comparison with literal integer < on another column comparison with literal text WHERE that reads a scan from a lower bound]", access: "a scan from a lower bound"},
		{src: "select * from t where ? = k", args: []any{int64(1)}, want: "[= on the key comparison with argument int64 WHERE that reads a get of one key]", access: "a get of one key"},
		{src: "select * from t where 1 = x", want: "[WHERE with a column that the table does not have in a comparison, alone]"},
		// A scalar subquery of slice 15 has no type of its own here, and its value decides the access.
		{src: "select * from t where k = (select k from u) and a = 'x'", want: "[= on the key comparison with a subquery = on another column comparison with literal text WHERE that reads ]"},
		{src: "select * from t where (select a from u limit ?) > a", args: []any{int64(1)}, want: "[< on another column comparison with a subquery WHERE that reads ]"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			sel := s.(*stmt.Select)
			want := c.want
			if want == "" {
				want = "[]"
			}
			is.Equal(t, want, fmt.Sprint(stmttest.WhereCases(columns, sel, c.args)))
			if sel.Where != nil {
				is.Equal(t, c.access, stmttest.KeyAccess(columns, sel, c.args))
			}
		})
	}
}

func TestValueFirstCases(t *testing.T) {
	cases := []struct {
		src  string
		args []any
		want string
	}{
		{src: "select * from t where k = 1 and a > 'x'", want: "[]"},
		{src: "select * from t where 1 < k", want: "[value on the left of <]"},
		{src: "select * from t where 1 = k and ? >= a and b <= 2 and c is null and x'00' != d", args: []any{int64(1)}, want: "[value on the left of = value on the left of >= value on the left of !=]"},
		{src: "select * from t where null > k and ? <> a", args: []any{nil}, want: "[value on the left of > value on the left compared with NULL value on the left of != value on the left compared with NULL]"},
		// With too few arguments, whether a parameter is NULL is not known.
		{src: "select * from t where ? > k", want: "[value on the left of >]"},
		{src: "select * from t where 5 = nope", want: "[value on the left of =]"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, c.want, fmt.Sprint(stmttest.ValueFirstCases(s.(*stmt.Select), c.args)))
		})
	}
}

func TestChosenAccess(t *testing.T) {
	// The table t (k int primary key, a int not null, b text, c real) of the README of the engine, with
	// the indexes ia on (a) and iab on (a, b), created in that order, and ic on (c desc).
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "a", Type: "INT"},
		{Name: "b", Type: "TEXT", Nullable: true},
		{Name: "c", Type: "REAL", Nullable: true},
	}
	indexes := []stmttest.TableIndex{
		{Name: "ia", Columns: []stmttest.IndexKeyColumn{{Position: 1}}},
		{Name: "iab", Columns: []stmttest.IndexKeyColumn{{Position: 1}, {Position: 2}}},
		{Name: "ic", Columns: []stmttest.IndexKeyColumn{{Position: 3, Descending: true}}},
	}
	cases := []struct {
		src  string
		args []any
		want string
	}{
		{src: "select * from t where k = 1 and a = 2", want: "a get of one key []interface {}{1}"},
		{src: "select * from t where a = 10", want: "a scan of the index ia with 1 pinned []interface {}{10}"},
		{src: "select * from t where a = 10 and b = 'x'", want: `a scan of the index iab with 2 pinned []interface {}{10, "x"}`},
		{src: "select * from t where a = 10 and b > 'x'", want: `a scan of the index iab with 1 pinned []interface {}{10} from a lower bound ("x"`},
		{src: "select * from t where a = 10 and k > 3", want: "a scan of the index ia with 1 pinned []interface {}{10} from a lower bound (3"},
		{src: "select * from t where k > 3 and c < 1.5", want: "a scan from a lower bound (3"},
		{src: "select * from t where c < 1.5 and c <= 1.5", want: "a scan of the index ic to an upper bound 1.5)"},
		{src: "select * from t where b is null and a = ?", args: []any{int64(1)}, want: "a scan of the index iab with 2 pinned []interface {}{1, interface {}(nil)}"},
		{src: "select * from t where a is null", want: "a scan of every row"},
		{src: "select * from t where a = 1 and a = 2", want: "a scan of the index ia with 1 pinned []interface {}{1}"},
		{src: "select * from t where b != 'x'", want: "a scan of every row"},
		{src: "select * from t where c = null", want: "no row"},
		{src: "select * from t where k is null and a = 1", want: "no row"},
		// A value on the left chooses the access of the comparison turned round.
		{src: "select * from t where 1 = k and 2 = a", want: "a get of one key []interface {}{1}"},
		{src: "select * from t where 10 = a and 'x' < b", want: `a scan of the index iab with 1 pinned []interface {}{10} from a lower bound ("x"`},
		{src: "select * from t where ? < k and 1.5 > c", args: []any{int64(3)}, want: "a scan from a lower bound (3"},
		{src: "select * from t where 1.5 >= c and c > ?", args: []any{0.5}, want: "a scan of the index ic from a lower bound (0.5 to an upper bound 1.5]"},
		{src: "select * from t where null = c", want: "no row"},
	}
	for _, c := range cases {
		t.Run(c.src, func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			a, ok := stmttest.ChosenAccess(columns, indexes, s.(*stmt.Select), c.args)
			is.True(t, ok)
			is.Equal(t, c.want, a.String())
		})
	}

	t.Run("should choose for an ORDER BY and a LIMIT as the agreed rules of slice 13 rank the candidates", func(t *testing.T) {
		// The table r (k int primary key, a int not null, b text, c real, d blob) of the README of the
		// engine, with the indexes rk on (k desc), ra on (a), rb on (b), rbc on (b, c desc), and rd on
		// (d), created in that order, and the cases of its table of examples with ORDER BY.
		columns := []stmttest.TableColumn{
			{Name: "k", Type: "INT", PrimaryKey: true},
			{Name: "a", Type: "INT"},
			{Name: "b", Type: "TEXT", Nullable: true},
			{Name: "c", Type: "REAL", Nullable: true},
			{Name: "d", Type: "BLOB", Nullable: true},
		}
		indexes := []stmttest.TableIndex{
			{Name: "rk", Columns: []stmttest.IndexKeyColumn{{Position: 0, Descending: true}}},
			{Name: "ra", Columns: []stmttest.IndexKeyColumn{{Position: 1}}},
			{Name: "rb", Columns: []stmttest.IndexKeyColumn{{Position: 2}}},
			{Name: "rbc", Columns: []stmttest.IndexKeyColumn{{Position: 2}, {Position: 3, Descending: true}}},
			{Name: "rd", Columns: []stmttest.IndexKeyColumn{{Position: 4}}},
		}
		cases := []struct {
			src  string
			args []any
			want string
		}{
			{src: "select * from r order by k", want: "a scan of every row, delivered forward"},
			{src: "select * from r order by k desc limit 3", want: "a scan of every row, delivered backward"},
			{src: "select * from r order by a", want: "a scan of the index ra, delivered forward"},
			{src: "select * from r order by c", want: "a scan of every row, sorted"},
			{src: "select * from r order by c desc, k limit 5", want: "a scan of every row, sorted"},
			{src: "select * from r order by b desc", want: "a scan of the index rb, delivered backward"},
			{src: "select * from r order by b desc, c limit 2", want: "a scan of the index rbc, delivered backward"},
			{src: "select * from r order by b, c", want: "a scan of every row, sorted"},
			{src: "select * from r where b = 'x' order by c desc", want: `a scan of the index rbc with 1 pinned []interface {}{"x"}, delivered forward`},
			{src: "select * from r where b is null order by b desc, c, k desc", want: "a scan of the index rbc with 1 pinned []interface {}{interface {}(nil)}, delivered backward"},
			{src: "select * from r where k > 3 order by a", want: "a scan from a lower bound (3, sorted"},
			{src: "select * from r where k > 3 order by a limit 1", want: "a scan of the index ra, delivered forward"},
			{src: "select * from r where a >= ? order by a desc limit ?", args: []any{int64(1), int64(2)}, want: "a scan of the index ra from a lower bound [1, delivered backward"},
			{src: "select * from r where b = 'x' order by a limit 1", want: `a scan of the index rb with 1 pinned []interface {}{"x"}, sorted`},
			{src: "select * from r order by a, k, b", want: "a scan of every row, sorted"},
			{src: "select * from r where k = 3 order by c limit 1", want: "a get of one key []interface {}{3}, delivered forward"},
			{src: "select * from r where c > null order by d", want: "no row, delivered forward"},
			{src: "select * from r where b = 'x' and c > 1.5 limit 1", want: `a scan of the index rbc with 1 pinned []interface {}{"x"} from a lower bound (1.5`},
			// A pinned column is taken out of the key wherever it is, and out of the ORDER BY.
			{src: "select * from r where c = 1.5 order by b", want: "a scan of the index rb, delivered forward"},
			{src: "select * from r where a = 1 order by a desc, k desc", want: "a scan of the index ra with 1 pinned []interface {}{1}, delivered backward"},
			{src: "select * from r where a = 1 order by a desc", want: "a scan of the index ra with 1 pinned []interface {}{1}, delivered forward"},
			// IS NULL of a column that does not take NULL pins nothing.
			{src: "select * from r where a is null order by a desc, k", want: "a scan of every row, sorted"},
			// A LIMIT without ORDER BY changes nothing in the choice.
			{src: "select * from r where k > 3 limit 1", want: "a scan from a lower bound (3"},
		}
		for _, c := range cases {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			a, ok := stmttest.ChosenAccess(columns, indexes, s.(*stmt.Select), c.args)
			is.True(t, ok, c.src)
			is.Equal(t, c.want, a.String(), c.src)
		}
	})

	t.Run("should choose goqite's index for its receive with a LIMIT, and the index of the range without one", func(t *testing.T) {
		columns := []stmttest.TableColumn{
			{Name: "id", Type: "TEXT", PrimaryKey: true},
			{Name: "queue", Type: "TEXT"},
			{Name: "timeout", Type: "TEXT"},
			{Name: "received", Type: "INT"},
			{Name: "priority", Type: "INT"},
			{Name: "created", Type: "TEXT"},
		}
		indexes := []stmttest.TableIndex{
			{Name: "goqite_queue_priority_created_idx", Columns: []stmttest.IndexKeyColumn{{Position: 1}, {Position: 4, Descending: true}, {Position: 5}}},
			{Name: "goqite_queue_timeout", Columns: []stmttest.IndexKeyColumn{{Position: 1}, {Position: 2}}},
		}
		args := []any{"q", "t", int64(3)}
		for src, want := range map[string]string{
			"select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created limit 1": `a scan of the index goqite_queue_priority_created_idx with 1 pinned []interface {}{"q"}, delivered forward`,
			"select id from goqite where queue = ? and ? >= timeout and received < ? order by priority desc, created":         `a scan of the index goqite_queue_timeout with 1 pinned []interface {}{"q"} to an upper bound "t"], sorted`,
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			a, ok := stmttest.ChosenAccess(columns, indexes, s.(*stmt.Select), args)
			is.True(t, ok, src)
			is.Equal(t, want, a.String(), src)
		}
	})

	t.Run("should choose the end of a key, the ranges of an OR, and an index that covers, each in its place among the rules", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			// The end of a key for a min or a max.
			{"select max(k) from t", "a scan from its end backward"},
			{"select min(c) from t", "a scan of the index ic that covers the statement from its end backward"},
			{"select max(b) from t where a = 10", "a scan of the index iab with 1 pinned []interface {}{10} that covers the statement from its end backward"},
			{"select max(b) from t where a = 10 and c > 1.0", "a scan of the index iab with 1 pinned []interface {}{10} from its end backward"},
			{"select max(b) from t", "a scan of every row"},
			{"select max(b), count(*) from t where a = 10", "a scan of the index iab with 1 pinned []interface {}{10} that covers the statement"},
			{"select max(b) from t where a = 10 group by k", "a scan of the index iab with 1 pinned []interface {}{10} that covers the statement, sorted"},
			{"select max(c) from t where k > 3", "a scan from a lower bound (3"},
			{"select max(c) from t where k > 3 and c is not null", "a scan from a lower bound (3"},
			// The ranges of an OR.
			{"select * from t where k = 5 or k > 7", "a scan of the ranges of an OR"},
			{"select * from t where a = 10 and (b = 'x' or b is null)", "a scan of the index iab with 1 pinned []interface {}{10} of the ranges of an OR"},
			{"select * from t where k < 3 or a = 10", "a scan of every row"},
			{"select * from t where k > 1 and (a = 2 or a = 3)", "a scan from a lower bound (1"},
			{"select * from t where a in (1, 2) and (k = 2 or k = 3)", "a scan of the index ia of each of []interface {}{1, 2}"},
			{"select * from t where (k = 1 or k = 9) order by a limit 1", "a scan of the index ia, delivered forward"},
			// An index that covers.
			{"select k, a from t where a = 10 and b > 'x'", `a scan of the index iab with 1 pinned []interface {}{10} from a lower bound ("x" that covers the statement`},
			{"select k, b from t where a = 10", "a scan of the index iab with 1 pinned []interface {}{10} that covers the statement"},
			{"select k, b, c from t where a = 10", "a scan of the index ia with 1 pinned []interface {}{10}"},
			{"select k, c from t order by k", "a scan of every row, delivered forward"},
			{"select k, b from t where a = 10 order by k limit 1", "a scan of the index ia with 1 pinned []interface {}{10}, delivered forward"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			q, named := s.(*stmt.Select), stmttest.Unnamed("t", columns, c.src)
			a, ok := stmttest.ChosenAccess(named, indexes, q, nil, stmttest.Ends(named, q, len(q.Where))...)
			is.True(t, ok, c.src)
			is.Equal(t, c.want, a.String(), c.src)
		}
	})

	t.Run("should report false for a select that SQLite or s4ql refuses", func(t *testing.T) {
		for src, args := range map[string][]any{
			"select * from t order by x":                nil,
			"select * from t order by a limit ?":        {int64(-1)},
			"select * from t where a = 1 limit ?":       {"2"},
			"select k + 1 as a from t order by a, nope": nil,
			"select k + 1 as a from t order by nope, a": nil,
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			_, ok := stmttest.ChosenAccess(columns, indexes, s.(*stmt.Select), args)
			is.True(t, !ok, src)
		}
		for _, src := range []string{"select * from t where x = 1", "select * from t where a = 'x'", "select * from t where a = ?",
			"select x, 1 as n from t order by a", "select a, x + 1 from t order by a", "select a = x from t", "select *, x from t where k = 1"} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			_, ok := stmttest.ChosenAccess(columns, indexes, s.(*stmt.Select), nil)
			is.True(t, !ok, src)
			is.Equal(t, "", stmttest.KeyAccess(columns, s.(*stmt.Select), nil), src)
		}
		// A valid non-alias ORDER BY column beside an alias of an expression is still accepted.
		s, err := stmt.Check("select k + 1 as a from t order by a, k")
		is.NotError(t, err)
		a, ok := stmttest.ChosenAccess(columns, indexes, s.(*stmt.Select), nil)
		is.True(t, ok)
		is.Equal(t, "a scan of every row", a.String())
	})
}

func TestIndexRule(t *testing.T) {
	tables := map[string][]stmttest.TableColumn{
		"t": {{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}},
		"u": {{Name: "v", Type: "TEXT", PrimaryKey: true}},
	}
	indexes := map[string]bool{"i": true}
	for _, c := range []struct{ src, want string }{
		{"create index j on t (a, k desc)", ""},
		{"create index t on nosuch (a)", "no such table: main.nosuch"},
		{"create index T on u (nosuch)", "there is already a table named T"},
		{"create index I on u (nosuch)", "index I already exists"},
		{`create index j on t (a, "z" desc, y)`, `no such column: "z" - should this be a string literal in single-quotes?`},
		{"create index j on t (a, z desc, y)", "no such column: z"},
		{"drop index I", ""},
		{"drop index t", "no such index: t"},
	} {
		s, err := stmt.Check(c.src)
		is.NotError(t, err, c.src)
		is.Equal(t, c.want, stmttest.IndexRule(tables, indexes, s), c.src)
	}

	t.Run("should give nothing for a statement of IF NOT EXISTS or IF EXISTS that does nothing, and the plain statement's error otherwise", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"create index if not exists I on u (nosuch)", ""},
			{"create index if not exists i on nosuch (a)", "no such table: main.nosuch"},
			{"create index if not exists t on t (a)", "there is already a table named t"},
			{"create index if not exists j on t (z)", "no such column: z"},
			{"drop index if exists j", ""},
			{"drop index if exists t", ""},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, c.want, stmttest.IndexRule(tables, indexes, s), c.src)
		}
	})
}

func TestExistsRule(t *testing.T) {
	tables := map[string][]stmttest.TableColumn{
		"t": {{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}},
		"u": {{Name: "v", Type: "TEXT", PrimaryKey: true}},
	}
	indexes := map[string]bool{"i": true}
	for _, c := range []struct{ src, want string }{
		{"create table if not exists T (x blob primary key, x int) strict, without rowid", "a table of the name exists"},
		{"create table t (k int primary key) strict, without rowid", ""},
		{"create table if not exists i (k int primary key) strict, without rowid", ""},
		{"create table if not exists w (k int primary key) strict, without rowid", ""},
		{"drop table if exists w", "no table of the name exists"},
		{"drop table if exists I", "no table of the name exists, and an index has it"},
		{"drop table if exists U", ""},
		{"drop table w", ""},
		{"create index if not exists i on u (v)", "an index of the name exists"},
		{`create index if not exists "I" on t (a, nosuch)`, "an index of the name exists, and the table lacks a column of the statement"},
		{"create index if not exists i on nosuch (a)", ""},
		{"create index if not exists t on t (a)", ""},
		{"create index if not exists j on t (a)", ""},
		{"create index i on t (a)", ""},
		{"drop index if exists j", "no index of the name exists"},
		{"drop index if exists T", "no index of the name exists, and a table has it"},
		{"drop index if exists i", ""},
		{"drop index j", ""},
		{"select * from t", ""},
	} {
		s, err := stmt.Check(c.src)
		is.NotError(t, err, c.src)
		is.Equal(t, c.want, stmttest.ExistsRule(tables, indexes, s), c.src)
	}

	t.Run("should follow the tables and the indexes that it is given, as a drop table leaves them without the indexes of its table", func(t *testing.T) {
		after := map[string][]stmttest.TableColumn{"u": tables["u"]}
		s, err := stmt.Check("create index if not exists i on t (a)")
		is.NotError(t, err)
		is.Equal(t, "", stmttest.ExistsRule(after, map[string]bool{}, s))
		s, err = stmt.Check("drop index if exists i")
		is.NotError(t, err)
		is.Equal(t, "no index of the name exists", stmttest.ExistsRule(after, map[string]bool{}, s))
	})
}

func TestTwiceRule(t *testing.T) {
	twice := func(clause string, offset int) string {
		return fmt.Sprintf("s4ql: not supported: column named twice in %v (at offset %v)", clause, offset)
	}
	columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: "INT"}}
	for _, tc := range []struct{ name, src, want string }{
		{"should refuse a column of ORDER BY with its table and without", "select k from t order by v, t.v", twice("ORDER BY", 28)},
		{"should refuse a term of GROUP BY with its table and without", "select count(*) from t group by v + 1, t.v + 1", twice("GROUP BY", 39)},
		{"should refuse a column of * by its position and its name", "select * from t order by v desc, 2", twice("ORDER BY", 33)},
		{"should refuse an alias of a value after * twice", "select *, v + 1 as n from t order by n, 3", twice("ORDER BY", 40)},
		{"should refuse a term of GROUP BY and its alias", "select v + 1 as n, count(*) from t group by v + 1, n", twice("GROUP BY", 51)},
		{"should take the column of the name of an alias", "select v + 1 as k, count(*) from t group by v + 1, k", ""},
		{"should take an alias beside the column of its name", "select k as v from t order by v, t.v", ""},
		{"should take two columns", "select k from t order by v, t.k", ""},
		{"should take a term of GROUP BY and one of ORDER BY", "select t.v from t group by t.v order by t.v", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err)
			is.Equal(t, tc.want, stmttest.TwiceRule(columns, s.(*stmt.Select)))
		})
	}
}

func TestOrderRule(t *testing.T) {
	tables := map[string][]stmttest.TableColumn{
		"t": {{Name: "a", Type: "INT"}, {Name: "K", Type: "INT", PrimaryKey: true}},
		"u": {{Name: "v", Type: "TEXT", PrimaryKey: true}, {Name: "w", Type: "INT", Nullable: true}},
		// With the unique sets (n), (e), and (s, n).
		"q": {{Name: "K", Type: "INT", PrimaryKey: true}, {Name: "e", Type: "TEXT"}, {Name: "n", Type: "INT", Nullable: true}, {Name: "s", Type: "INT"}, {Name: "b", Type: "INT"}},
		"p": {{Name: "K", Type: "INT", PrimaryKey: true}, {Name: "s", Type: "INT"}, {Name: "b", Type: "INT"}},
		// With the unique set (r, a).
		"r": {{Name: "K", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}, {Name: "r", Type: "REAL"}},
		// A key of several columns.
		"c": {{Name: "x", Type: "INT", PrimaryKey: true}, {Name: "y", Type: "INT", PrimaryKey: true}, {Name: "z", Type: "INT"}},
	}
	columnsOf := func(name string) (string, []stmttest.TableColumn) {
		for table, columns := range tables {
			if strings.EqualFold(table, name) {
				return table, columns
			}
		}
		return "", nil
	}
	uniqueOf := func(table string, _ []stmttest.TableColumn) []stmttest.UniqueSet {
		return map[string][]stmttest.UniqueSet{
			"q": {{Index: "i", Columns: []int{2}}, {Index: "j", Columns: []int{1}}, {Index: "l", Columns: []int{3, 2}}},
			"r": {{Index: "i", Columns: []int{2, 1}}},
			"p": {{Index: "i", Columns: []int{0, 1}}, {Index: "j", Columns: []int{1, 2}}},
		}[table]
	}
	const (
		unordered = "s4ql: not supported: LIMIT without ORDER BY (at offset %v)"
		ties      = "s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset %v)"
	)
	for _, c := range []struct{ src, want string }{
		{"select * from t", ""},
		{"select * from t order by a", ""},
		{"select * from t order by k limit 1", ""},
		{"select * from T order by a desc, k desc limit ?", ""},
		{"select x.a from t as x order by x.k limit 1", ""},
		{"select x.a from t as x order by x.a limit 1", ""},
		{"select x.k from t as x order by x.a limit 1", fmt.Sprintf(ties, 42)},
		{"select a, 1, a + 1 from t order by a limit 1", ""},
		{"select a, k + 1 from t order by a limit 1", fmt.Sprintf(ties, 40)},
		{"select a, randomblob(1) from t order by a limit 1", fmt.Sprintf(ties, 48)},
		{"select a, (select max(v) from u) from t order by a limit 1", ""},
		{"select a, (select max(v) from u where w = a) from t order by a limit 1", fmt.Sprintf(ties, 69)},
		{"select a, (select max(v) from u where w = k) from t order by a limit 1", fmt.Sprintf(ties, 69)},
		{"select r from r order by r limit 1", fmt.Sprintf(ties, 33)},
		{"select r from r where r = 0.0 limit 1", fmt.Sprintf(unordered, 36)},
		{"select r, a from r where r = 0.0 order by a limit 1", ""},
		{"select T.* from T limit 1", fmt.Sprintf(unordered, 24)},
		{"select a from t as x limit 1", fmt.Sprintf(unordered, 27)},
		{"select * from t limit 1", fmt.Sprintf(unordered, 22)},
		{"select * from t where k = 1 limit 0", ""},
		{"select * from t where ? = k and a > 1 limit 1", ""},
		{"select * from t where k = 1 or a = 1 limit 1", fmt.Sprintf(unordered, 43)},
		{"select * from t where k in (1) limit 1", fmt.Sprintf(unordered, 37)},
		{"select * from t where k >= 1 and k <= 1 limit 1", fmt.Sprintf(unordered, 46)},
		{"select * from t where k = a limit 1", fmt.Sprintf(unordered, 34)},
		{"select * from q where n = 1 limit 1", ""},
		{"select * from q where n is null limit 1", fmt.Sprintf(unordered, 38)},
		{"select * from q where s = 1 order by n limit 1", fmt.Sprintf(ties, 45)},
		{"select * from q where n = 1 order by s limit 1", ""},
		{"select * from c where y = 1 order by x desc limit 1", ""},
		{"select * from c where y = 1 order by z limit 1", fmt.Sprintf(ties, 45)},
		{"select k, (select z from c where x = k order by y limit 1) from t", ""},
		{"select k, (select z from c where x = k limit 1) from t", fmt.Sprintf(unordered, 45)},
		{"select * from t order by a limit 3", fmt.Sprintf(ties, 33)},
		{"select * from nosuch limit 1", ""},
		{"select * from c order by y, z, x limit 1", ""},
		{"select * from c order by y, z limit 1", "s4ql: not supported: LIMIT under an ORDER BY that can tie (at offset 36)"},
		{"select * from c limit 1", fmt.Sprintf(unordered, 22)},
		// A column of the statement around a subquery is the same in each of its rows, and so is a value, also of a DISTINCT.
		{"select k from t where a = (select t.k from q limit 1)", ""},
		{"select k, (select t.a from q order by b limit 1) from t", ""},
		{"select k from t where a in (select q.b from q where q.b > t.a limit 1)", fmt.Sprintf(unordered, 68)},
		{"select k from t where a in (select t.k + 1 from q order by b limit 1)", ""},
		{"select k from t where a in (select t.k + b from q limit 1)", fmt.Sprintf(unordered, 56)},
		{"select k from t where a in (select distinct t.k from q limit 1)", ""},
		{"select k from t where a in (select distinct b from q where b = t.k limit 1)", ""},
		{"select k from t where a in (select distinct b + 1 from q where b = 2 limit 1)", ""},
		{"select k from t where a in (select distinct b + s from q where b = 2 limit 1)", "s4ql: not supported: LIMIT on SELECT DISTINCT without ORDER BY (at offset 75)"},
		{"delete from t where a in (select distinct t.k from q limit 1)", ""},
		// One of EXISTS needs no order, also on a side of an OR.
		{"select k from t where k = 1 or exists (select b from q limit 1)", ""},
		{"select k from t where k = 1 or not exists (select distinct b from q where b > 2 limit 2)", ""},
		// The subqueries come first, in the order of the text, and then the select.
		{"select * from t where k = (select v from u order by v limit 1) order by a limit 1", ""},
		{"select * from t where k > (select v from u order by v limit 1) order by a limit 1", fmt.Sprintf(ties, 80)},
		{"select * from t where k = (select v from u order by w limit 1) order by a limit 1", fmt.Sprintf(ties, 60)},
		{"select * from t where k = (select w from u order by w limit 1) order by a limit 1", ""},
		{"select * from t where k = (select v from u order by v) and a = (select w from u limit 0) order by k limit 1", fmt.Sprintf(unordered, 86)},
		{"update t set a = 1 where k = (select v from u limit ?)", fmt.Sprintf(unordered, 52)},
		{"delete from t where k = (select v from u order by w desc limit 1)", fmt.Sprintf(ties, 63)},
		{"delete from t where k = (select v from u order by v desc limit 1)", ""},
		{"insert into t values (1, 2)", ""},
		// A unique set does as the key where none of its columns takes NULL.
		{"select * from q order by e desc limit 1", ""},
		{"select * from q order by s, e limit 1", ""},
		{"select K as e from q order by e limit 1", ""},
		{"select s as e from q order by e limit 1", ""},
		{"select s as e, k from q order by e limit 1", fmt.Sprintf(ties, 41)},
		{"select * from q order by n limit 1", fmt.Sprintf(ties, 33)},
		{"select * from q order by n, s limit 1", fmt.Sprintf(ties, 36)},
		{"select * from q order by n, k limit 1", ""},
		{"select * from q limit 1", fmt.Sprintf(unordered, 22)},
		{"select * from p order by b, s limit 1", ""},
		{"select * from p order by s limit 1", fmt.Sprintf(ties, 33)},
		{"delete from t where k = (select k from q order by e limit 1)", ""},
		// The numbers of a row_number differ within a partition.
		{"select *, row_number() over (order by a, k) as n from t order by n limit 2", ""},
		{"select a, row_number() over (partition by a order by k) as n from t order by n, a limit 2", ""},
		{"select a, row_number() over (partition by a order by k) as n from t order by n limit 2", fmt.Sprintf(ties, 85)},
		{"select a + 1 as m, row_number() over (partition by a + 1 order by k) as n from t order by m, n limit 2", ""},
		{"select a, row_number() over (partition by a + 1 order by k) as n from t order by a, n limit 2", ""},
		{"select a, row_number() over (partition by k + 1 order by k) as n from t order by a, n limit 2", ""},
		{"select k, row_number() over (partition by a + 1 order by k) as n from t order by n limit 2", fmt.Sprintf(ties, 89)},
		// A DISTINCT compares its one column, whatever the key.
		{"delete from t where k = (select distinct w from u limit 1)", "s4ql: not supported: LIMIT on SELECT DISTINCT without ORDER BY (at offset 56)"},
		{"delete from t where k = (select distinct w from u order by w limit 1)", ""},
		{"delete from t where k = (select distinct w from u where w = 1 limit 1)", ""},
		{"delete from t where exists (select distinct w from u limit 1)", ""},
		{"delete from t where exists (select v from u limit 1)", ""},
		{"select k from t where not exists (select v from u where w = a order by w limit 1)", ""},
		{"select exists (select distinct w from u limit 1), a from t", ""},
	} {
		s, err := stmt.Check(c.src)
		is.NotError(t, err, c.src)
		is.Equal(t, c.want, stmttest.OrderRule(s, make([]any, s.Parameters()), columnsOf, uniqueOf), c.src)
		is.Equal(t, c.want != "", stmttest.OrderRefusal(c.want), c.src)
	}

	t.Run("should take the type of an argument for whether an expression of the ORDER BY can be a zero of either sign", func(t *testing.T) {
		const src = "select 1 / (r - ?) as x from r order by x limit 2"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		is.Equal(t, fmt.Sprintf(ties, 48), stmttest.OrderRule(s, []any{int64(3)}, columnsOf, uniqueOf))
		is.Equal(t, "", stmttest.OrderRule(s, []any{nil}, columnsOf, uniqueOf))
	})
}

func TestComputedTypeRule(t *testing.T) {
	// The table t (k int primary key, s text default ('a' || 'b'), n int not null, c text).
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "s", Type: "TEXT", Nullable: true, Default: "'a' || 'b'"},
		{Name: "n", Type: "INT"},
		{Name: "c", Type: "TEXT", Nullable: true},
	}

	t.Run("should refuse a value of another type also where NOT NULL comes first for an insert that computes no default", func(t *testing.T) {
		for _, c := range []struct {
			src            string
			args           []any
			want, computed string
		}{
			{src: "insert into t (k, n) values (1, 1)"},
			{src: "insert into t (k, n) values (1, null)"},
			{src: "insert into t (k, n, c) values (1, 1, 3)", want: "s4ql: not supported: an integer literal for the column t.c of type TEXT", computed: "s4ql: not supported: an integer literal for the column t.c of type TEXT"},
			{src: "insert into t (k, n, c) values (1, null, 3)", computed: "s4ql: not supported: an integer literal for the column t.c of type TEXT"},
			{src: "insert into t (n, c) values (1, 3)", computed: "s4ql: not supported: an integer literal for the column t.c of type TEXT"},
			{src: "insert into t (k, n, c) values (?, ?, ?)", args: []any{nil, "x", int64(3)}, computed: "s4ql: not supported: argument 2, which is text, for the column t.n of type INT"},
			{src: "insert into t (k, n, nosuch) values (1, 1, 3)"},
			{src: "insert into t (k, n) values (1, ?)", args: []any{}},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			is.Equal(t, c.want, stmttest.TypeRule("t", columns, s.(*stmt.Insert), c.args), c.src)
			is.Equal(t, c.computed, stmttest.ComputedTypeRule("t", columns, s.(*stmt.Insert), c.args), c.src)
		}
	})
}

func TestDefaultExpression(t *testing.T) {
	t.Run("should read the expression of a default from the text that SQLite keeps for it, also with comments, and no literal", func(t *testing.T) {
		for _, c := range []struct {
			typ, dflt string
			want      stmt.ExpressionKind
			ok        bool
		}{
			{typ: "INT", dflt: "1 + 2", want: stmt.ExprAdd, ok: true},
			{typ: "TEXT", dflt: "'m_' || lower(hex(x'00ff'))", want: stmt.ExprConcat, ok: true},
			{typ: "TEXT", dflt: "lower('A')", want: stmt.ExprCall, ok: true},
			{typ: "INT", dflt: "-(1 + 2)", want: stmt.ExprNegate, ok: true},
			// SQLite keeps the text with its comments, and a comment to the end of the line may end it.
			{typ: "INT", dflt: "9223372036854775807 + 1 -- c\n", want: stmt.ExprAdd, ok: true},
			{typ: "INT", dflt: "9223372036854775807 + 1 -- c", want: stmt.ExprAdd, ok: true},
			{typ: "TEXT", dflt: "'a' /* c */ || 'b' -- d", want: stmt.ExprConcat, ok: true},
			// No default, a literal, and a text that is no default of a column of the type.
			{typ: "INT", dflt: ""},
			{typ: "INT", dflt: "1"},
			{typ: "INT", dflt: "-1"},
			{typ: "TEXT", dflt: "'a'"},
			{typ: "INT", dflt: "null"},
			{typ: "REAL", dflt: "1 + 2"},
			{typ: "INT", dflt: "1 +"},
			{typ: "INT", dflt: "1 = 1"},
			{typ: "TEXT", dflt: "upper('A')", want: stmt.ExprCall, ok: true},
			{typ: "TEXT", dflt: "quote('a')"},
		} {
			e, ok := stmttest.DefaultExpression(c.typ, c.dflt)
			is.Equal(t, c.ok, ok, c.dflt)
			if ok {
				is.Equal(t, c.want, e.Kind, c.dflt)
			}
		}
	})
}

func TestDefaultFailure(t *testing.T) {
	// The table t (k int primary key, s text default ('a' || 'b'), o int default (largest + 1),
	// z int not null default (1 / (2 - 2)), l int default 7, n int not null).
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "s", Type: "TEXT", Nullable: true, Default: "'a' || 'b'"},
		{Name: "o", Type: "INT", Nullable: true, Default: "9223372036854775807 + 1"},
		{Name: "z", Type: "INT", Default: "1 / (2 - 2) -- c"},
		{Name: "l", Type: "INT", Nullable: true, Default: "7"},
		{Name: "n", Type: "INT"},
	}
	insert := func(t *testing.T, src string) *stmt.Insert {
		t.Helper()
		s, err := stmt.Check(src)
		is.NotError(t, err, src)
		return s.(*stmt.Insert)
	}

	t.Run("should give the first default that fails, in the order of the table, of the columns that the insert leaves out, and its message", func(t *testing.T) {
		for _, c := range []struct {
			src      string
			computes bool
			column   string
			message  string
		}{
			{src: "insert into t (k, n) values (1, 1)", computes: true, column: "o", message: "s4ql: integer overflow in + in the DEFAULT of the column t.o"},
			{src: "insert into t (n, k) values (1, null)", computes: true, column: "o", message: "s4ql: integer overflow in + in the DEFAULT of the column t.o"},
			{src: "insert into t (k, n, o) values (1, 1, 2)", computes: true, column: "z", message: "s4ql: division by zero in / in the DEFAULT of the column t.z"},
			{src: "insert into t (k, n, o, s) values (1, 1, null, null) on conflict (k) do nothing", computes: true, column: "z", message: "s4ql: division by zero in / in the DEFAULT of the column t.z"},
			// No default fails, and the insert leaves no default out that is an expression.
			{src: "insert into t (k, n, o, z) values (1, 1, 2, 3)", computes: true},
			{src: "insert into t (k, s, o, z, n) values (1, 'x', 2, 3, 4)"},
			{src: "insert into t values (1, 'x', 2, 3, 4, 5)"},
			// SQLite does not prepare the insert.
			{src: "insert into t (k, nosuch) values (1, 2)"},
			{src: "insert into t values (1, 2)"},
		} {
			computes, column, f, err := stmttest.DefaultFailure(columns, insert(t, c.src), 0, walkQuery(t))
			is.NotError(t, err, c.src)
			is.Equal(t, c.computes, computes, c.src)
			is.Equal(t, c.column, column, c.src)
			is.Equal(t, c.message != "", f != nil, c.src)
			if f != nil {
				is.Equal(t, c.message, stmttest.DefaultMessage("t", column, *f), c.src)
				is.True(t, stmttest.IsDefaultMessage(c.message), c.message)
			}
		}
	})

	t.Run("should give a text that is too long under a length limit, and none without one", func(t *testing.T) {
		long := []stmttest.TableColumn{
			{Name: "k", Type: "INT", PrimaryKey: true},
			{Name: "a", Type: "TEXT", Nullable: true, Default: "hex(hex('" + strings.Repeat("a", 300) + "'))"},
		}
		computes, column, f, err := stmttest.DefaultFailure(long, insert(t, "insert into t (k) values (1)"), 1000, walkQuery(t))
		is.NotError(t, err)
		is.True(t, computes)
		is.Equal(t, "a", column)
		is.True(t, f != nil && f.Kind == expr.ErrTooLong, fmt.Sprint(f))
		computes, _, f, err = stmttest.DefaultFailure(long, insert(t, "insert into t (k) values (1)"), 0, walkQuery(t))
		is.NotError(t, err)
		is.True(t, computes)
		is.True(t, f == nil)
	})

	t.Run("should give the failure of a default that calls randomblob, in its length or of the length, and of strftime that is too long", func(t *testing.T) {
		for _, c := range []struct {
			typ, dflt string
			limit     int
			want      string
		}{
			{"BLOB", "randomblob(9223372036854775807 + 1)", 0, "s4ql: integer overflow in + in the DEFAULT of the column t.v"},
			{"BLOB", "randomblob(16 / (2 - 2))", 0, "s4ql: division by zero in / in the DEFAULT of the column t.v"},
			{"TEXT", "'m_' || lower(hex(randomblob(1 - 2)))", 0, "s4ql: length of randomblob that is NULL or below 1 in randomblob in the DEFAULT of the column t.v"},
			{"BLOB", "randomblob(1001)", 1000, "s4ql: text or blob longer than the length limit in randomblob in the DEFAULT of the column t.v"},
			{"TEXT", "hex(randomblob(500))", 1000, "s4ql: text or blob longer than the length limit in hex in the DEFAULT of the column t.v"},
			{"TEXT", "strftime('%Y' || '" + strings.Repeat("a", 996) + "')", 1000, "s4ql: text or blob longer than the length limit in strftime in the DEFAULT of the column t.v"},
			{"BLOB", "randomblob(1000)", 1000, ""},
			{"TEXT", "'m_' || lower(hex(randomblob(16)))", 0, ""},
			{"TEXT", "strftime('%Y-%m-%dT%H:%M:%fZ')", 1000, ""},
			{"TEXT", "strftime('%Q')", 0, ""},
		} {
			columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "v", Type: c.typ, Nullable: true, Default: c.dflt}}
			computes, column, f, err := stmttest.DefaultFailure(columns, insert(t, "insert into t (k) values (1)"), c.limit, walkQuery(t))
			is.NotError(t, err, c.dflt)
			is.True(t, computes, c.dflt)
			is.Equal(t, c.want != "", f != nil, c.dflt)
			if f != nil {
				is.Equal(t, "v", column)
				is.Equal(t, c.want, stmttest.DefaultMessage("t", column, *f), c.dflt)
			}
		}
	})

	t.Run("should give the error of a query that SQLite refuses", func(t *testing.T) {
		computes, _, _, err := stmttest.DefaultFailure(columns, insert(t, "insert into t (k, n) values (1, 1)"), 0, func(string, []any) ([]string, error) {
			return nil, errors.New("refused")
		})
		is.True(t, computes)
		is.True(t, err != nil)
	})
}

func TestJustifyDefault(t *testing.T) {
	read := func(t *testing.T, c stmttest.TableColumn) stmt.Expression {
		t.Helper()
		e, ok := stmttest.DefaultExpression(c.Type, c.Default)
		is.True(t, ok, c.Default)
		return e
	}
	overflow := stmttest.Failure{Kind: expr.ErrOverflow, Op: stmt.ExprAdd}
	zero := stmttest.Failure{Kind: expr.ErrDivisionByZero, Op: stmt.ExprDivide}
	infinite := stmttest.Failure{Kind: expr.ErrNotFinite, Op: stmt.ExprMultiply}

	t.Run("should justify an evaluation error where SQLite computes the text of the default to a value that s4ql refuses", func(t *testing.T) {
		for _, c := range []struct {
			column stmttest.TableColumn
			f      stmttest.Failure
		}{
			{stmttest.TableColumn{Name: "v", Type: "INT", Default: "9223372036854775807 + 1"}, overflow},
			{stmttest.TableColumn{Name: "v", Type: "INTEGER", Default: "1 / (9223372036854775807 + 1) -- c"}, overflow},
			{stmttest.TableColumn{Name: "v", Type: "INT", Default: "(9223372036854775807 + 1) / (1 - 1)"}, overflow},
			{stmttest.TableColumn{Name: "v", Type: "INT", Default: "1 / (2 - 2)"}, zero},
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "1.5 / (1 - 1)"}, zero},
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "1e308 * 10.0"}, infinite},
			// A later operator makes the infinity finite, and NULL of a NaN.
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "1 / (1e308 * 10.0)"}, infinite},
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "1e308 * 10.0 - 1e308 * 10.0"}, infinite},
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "(9223372036854775807 + 1) * 0.5"}, overflow},
			// randomblob gives one byte for a length that is NULL or below 1, and of the integer part of
			// a real.
			{stmttest.TableColumn{Name: "v", Type: "BLOB", Default: "randomblob(16 / (2 - 2))"}, zero},
			{stmttest.TableColumn{Name: "v", Type: "TEXT", Default: "'m_' || lower(hex(randomblob(1 - 2)))"}, stmttest.Failure{Kind: expr.ErrRandomLength, Op: stmt.ExprCall, Function: stmt.FuncRandomblob}},
			{stmttest.TableColumn{Name: "v", Type: "BLOB", Default: "randomblob((9223372036854775807 + 1) / 9223372036854775807)"}, overflow},
			// SQLite's string or blob too big, for a length that the overflow makes a real.
			{stmttest.TableColumn{Name: "v", Type: "TEXT", Default: "hex(randomblob(9223372036854775807 + 1))"}, overflow},
		} {
			why, err := stmttest.JustifyDefault(c.column, read(t, c.column), c.f, walkQuery(t))
			is.NotError(t, err, c.column.Default)
			is.Equal(t, "", why, c.column.Default)
		}
	})

	t.Run("should not justify it where SQLite computes a value that s4ql does not refuse, or reads the text otherwise than the pass", func(t *testing.T) {
		smallest := stmttest.TableColumn{Name: "v", Type: "INT", Default: "-9223372036854775807 - 1"}
		// The pass's reading of the subtraction with its operands the other way around.
		turned := read(t, smallest)
		turned.Operands[0], turned.Operands[1] = turned.Operands[1], turned.Operands[0]
		// A length of randomblob read the other way around has another length, so other bytes.
		randomLength := stmttest.TableColumn{Name: "v", Type: "TEXT", Default: "hex(randomblob(5 - 2))"}
		turnedLength := read(t, randomLength)
		length := &turnedLength.Operands[0].Operands[0]
		length.Operands = []stmt.Expression{length.Operands[1], length.Operands[0]}
		for _, c := range []struct {
			column stmttest.TableColumn
			e      stmt.Expression
			f      stmttest.Failure
			why    string
		}{
			{smallest, read(t, smallest), overflow, "to a value that is neither NULL nor a real"},
			{smallest, turned, overflow, "otherwise than the statement pass"},
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "1.5 * 2"}, stmt.Expression{}, zero, "to a real"},
			{stmttest.TableColumn{Name: "v", Type: "REAL", Default: "(9223372036854775807 + 1) * 0.5"}, stmt.Expression{}, zero, "to a real"},
			{stmttest.TableColumn{Name: "v", Type: "TEXT", Default: "'a' || 'b'"}, stmt.Expression{}, overflow, "to a value that is neither NULL nor a real"},
			{stmttest.TableColumn{Name: "v", Type: "TEXT", Default: "strftime('%Y')"}, stmt.Expression{}, overflow, "to a value that is neither NULL nor a real"},
			{randomLength, turnedLength, zero, "otherwise than the statement pass"},
		} {
			e := c.e
			if !e.Present() {
				e = read(t, c.column)
			}
			why, err := stmttest.JustifyDefault(c.column, e, c.f, walkQuery(t))
			is.NotError(t, err, c.column.Default)
			is.True(t, why != "" && strings.Contains(why, c.why), c.column.Default+": "+why)
		}
	})

	t.Run("should give the error of a query that SQLite refuses", func(t *testing.T) {
		c := stmttest.TableColumn{Name: "v", Type: "INT", Default: "1 / (1 - 1)"}
		_, err := stmttest.JustifyDefault(c, read(t, c), zero, func(string, []any) ([]string, error) { return nil, errors.New("refused") })
		is.True(t, err != nil)
	})
}

func TestIsDefaultMessage(t *testing.T) {
	t.Run("should take the message of an evaluation error of a default, and no other", func(t *testing.T) {
		for message, want := range map[string]bool{
			"s4ql: integer overflow in + in the DEFAULT of the column t.v":                                                   true,
			"s4ql: division by zero in / in the DEFAULT of the column a b.c d":                                               true,
			"s4ql: real result that is not finite in * in the DEFAULT of the column t.v":                                     true,
			"s4ql: length of randomblob that is NULL or below 1 in randomblob in the DEFAULT of the column t.v":              true,
			"s4ql: time outside the range of the date and time functions in strftime in the DEFAULT of the column q.created": true,
			"s4ql: integer overflow in + (at offset 17)":                                                                     false,
			"s4ql: integer overflow in + in the DEFAULT of the column ":                                                      false,
			"s4ql: not supported: x in the DEFAULT of the column t.v":                                                        false,
			"19/1299: NOT NULL constraint failed: t.v":                                                                       false,
			"": false,
		} {
			is.Equal(t, want, stmttest.IsDefaultMessage(message), message)
		}
	})
}

func TestSelectListRefusals_clauses(t *testing.T) {
	columns := []stmttest.TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "s", Type: "TEXT", Nullable: true}}
	columnsOf := func(string) (string, []stmttest.TableColumn) { return "t", columns }

	tests := []struct {
		src  string
		want string
	}{
		{"select sum(k) from t group by s*unixepoch()", "column of type TEXT in arithmetic (at offset 30)"},
		{"select sum(k) from t group by k, lower(k)", "column of type INT in a call of lower (at offset 39)"},
		{"select k from t group by k having count(*) > 0 or max(s) = 1", "text compared with an integer (at offset 50)"},
		{"select k from t group by k order by max(s) + 1", "aggregate of type text in arithmetic (at offset 36)"},
		{"select k from t where k = (select max(k) from t group by -s)", "column of type TEXT in arithmetic (at offset 58)"},
		{"select sum(k) as n from t group by s having max(s) > 'a' order by max(s), s", ""},
	}
	for _, test := range tests {
		t.Run("should give the refusals of the types in GROUP BY, HAVING, and ORDER BY: "+test.src, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			var want []string
			if test.want != "" {
				want = []string{"s4ql: not supported: " + test.want}
			}
			is.Equal(t, fmt.Sprint(want), fmt.Sprint(stmttest.SelectListRefusals("t", columns, s, nil, columnsOf)))
		})
	}
}
