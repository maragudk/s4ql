package core_test

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// oddTexts are texts for defaults with what the literal of a default in SQL must get right: single
// quotes, alone, doubled, and at the ends, a double quote, a backslash, the starts of comments, a
// semicolon, line breaks and other control characters, a byte-order mark, line and paragraph
// separators, combining and multi-byte characters, the largest code point, and texts that read like
// other literals.
var oddTexts = []string{"'", "''", "'a'", "a'", "'a", `"`, `""`, `\`, `\'`, "--", "/*", "*/", ";", "a;--b", "\n", "\r\n", "\t", "\x01", "\x7f",
	"\ufeff", "\u2028\u2029", "e\u0301", "日本語", "🥪", "\U0010ffff", "x'00'", "null", "NULL", "1", "-0.0", "1e+00", " ", "  a  ", "$", "?", "?1", ":a", "@a"}

// everyByte is a blob of every byte value, in order, and then in reverse.
func everyByte() []byte {
	b := make([]byte, 512)
	for i := range 256 {
		b[i], b[511-i] = byte(i), byte(i)
	}
	return b
}

// defaultTables are tables with every kind of default that a column can have: for each type, a
// column with each of the type's edges as its default, of which every other one takes NULL, and the
// primary key with the first; for text, a column for each of the odd texts too; for a blob, a blob
// of every byte value; and in each, NULL as the default of a column that takes NULL and of one that
// does not, beside a column of each kind without a default. Then a table whose primary key is
// DEFAULT NULL, one with a key of two columns that both have a default, and one with long defaults.
func defaultTables() []*s4qlpb.CreateTable {
	var tables []*s4qlpb.CreateTable
	for _, typ := range types {
		values := edges[typ]
		switch typ {
		case s4qlpb.Type_TYPE_TEXT:
			for _, s := range oddTexts {
				values = append(values, row(s)[0])
			}
		case s4qlpb.Type_TYPE_BLOB:
			values = append(values, row(everyByte())[0])
		}
		columns := make([]s4qlpb.Type, 1+len(values)+4)
		for i := range columns {
			columns[i] = typ
		}
		ct := typedTable("d_"+typeName(typ), columns...)
		ct.GetColumns()[0].SetDefault(literal(values[0]))
		for i, v := range values {
			c := ct.GetColumns()[1+i]
			c.SetDefault(literal(v))
			if i%2 == 1 {
				c.SetNullable(true)
			}
		}
		// NULL on a column that takes NULL and on one that does not, and no default on each.
		n := 1 + len(values)
		withDefault(nullableTable(ct, n, n+2), n, nil)
		withDefault(ct, n+1, nil)
		tables = append(tables, ct)
	}
	tables = append(tables, withDefault(withDefault(nullableTable(typedTable("k_null", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_REAL), 1), 0, nil), 1, 2.5))
	keyed := withDefault(withDefault(typedTable("k_two", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB), 0, -7), 1, "k'")
	keyed.SetPrimaryKey([]uint32{1, 0})
	tables = append(tables, withDefault(keyed, 2, []byte{}))
	long := strings.Repeat("a'b\"c\n", 20_000)
	tables = append(tables, withDefault(withDefault(typedTable("long", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB), 1, long), 2, []byte(long)))
	return append(tables, expressionTables()...)
}

// expressionTables are tables whose defaults are operations and calls, which the database keeps
// and never computes: one with a tree on its primary key and on columns of every type that a tree
// has, with every operator and every function, an operand of -0.0, which stays, each of the odd
// texts as an operand, and a blob of every byte value as an argument, beside a literal default and
// a column without one; one whose key of two columns has a tree on both; one with a tree of
// [format.MaxExpressionNodes] nodes, the most that the commit format allows; and goqite's table,
// whose defaults call strftime and randomblob, beside randomblob of the largest length and strftime
// of a format that gives NULL, on columns that take NULL. [deepTables] are apart from them.
func expressionTables() []*s4qlpb.CreateTable {
	add, subtract, multiply, divide := s4qlpb.Operator_OPERATOR_ADD, s4qlpb.Operator_OPERATOR_SUBTRACT, s4qlpb.Operator_OPERATOR_MULTIPLY, s4qlpb.Operator_OPERATOR_DIVIDE
	negate, concatenate := s4qlpb.Operator_OPERATOR_NEGATE, s4qlpb.Operator_OPERATOR_CONCATENATE
	lower, hexOf := s4qlpb.Function_FUNCTION_LOWER, s4qlpb.Function_FUNCTION_HEX

	odd := constant("")
	for _, s := range oddTexts {
		odd = operation(concatenate, odd, call(lower, constant(s)))
	}
	every := typedTable("x_every", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL,
		s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_INT)
	withExpression(every, 0, goqiteID())
	withExpression(every, 1, operation(add, operation(negate, constant(1)), operation(multiply, constant(2), operation(subtract, constant(7), constant(4)))))
	withExpression(every, 2, operation(divide, constant(math.MinInt64), operation(negate, constant(1))))
	withExpression(every, 3, operation(divide, operation(add, constant(math.Copysign(0, -1)), constant(3)), constant(2.0)))
	withExpression(every, 4, operation(negate, constant(math.Copysign(0, -1))))
	withExpression(every, 5, odd)
	withExpression(every, 6, call(hexOf, constant(everyByte())))
	withDefault(every, 7, "literal")
	nullableTable(every, 3, 5, 9)

	keyed := typedTable("x_two", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB)
	keyed.SetPrimaryKey([]uint32{1, 0})
	withExpression(withExpression(keyed, 0, operation(subtract, constant(4), constant(7))), 1, operation(concatenate, constant("b"), constant("a")))

	var wide func(nodes int) *s4qlpb.Expression
	wide = func(nodes int) *s4qlpb.Expression {
		if nodes == 1 {
			return constant(1)
		}
		left := (nodes - 1) / 2
		if left%2 == 0 {
			left++
		}
		return operation(multiply, wide(left), wide(nodes-1-left))
	}
	widest := withExpression(typedTable("x_wide", s4qlpb.Type_TYPE_INT), 0, operation(negate, wide(format.MaxExpressionNodes-1)))
	goqite := typedTable("x_goqite", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB,
		s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_TEXT)
	withExpression(withExpression(withExpression(withExpression(goqite, 0, goqiteRandomID()), 1, goqiteTime()), 2, goqiteTime()), 5, goqiteTime())
	withDefault(withDefault(goqite, 6, 0), 7, 0)
	withExpression(withExpression(goqite, 8, call(s4qlpb.Function_FUNCTION_RANDOMBLOB, constant(math.MaxInt64))), 9, call(s4qlpb.Function_FUNCTION_STRFTIME, constant("%Q")))
	nullableTable(goqite, 8, 9)
	return []*s4qlpb.CreateTable{every, keyed, widest, goqite}
}

// deepTables are tables with a default as deep as the commit format allows,
// [format.MaxExpressionDepth] nodes, of operations and of calls.
func deepTables() []*s4qlpb.CreateTable {
	deep := constant(1)
	for range format.MaxExpressionDepth - 1 {
		deep = operation(s4qlpb.Operator_OPERATOR_ADD, deep, constant(1))
	}
	calls := constant("a")
	for range format.MaxExpressionDepth - 1 {
		calls = call(s4qlpb.Function_FUNCTION_LOWER, calls)
	}
	return []*s4qlpb.CreateTable{withExpression(withExpression(typedTable("x_deep", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT), 1, deep), 2, calls)}
}

// storedTable is ct as the database stores it: a copy in which a default of -0.0 is 0.0.
func storedTable(ct *s4qlpb.CreateTable) *s4qlpb.CreateTable {
	ct = proto.CloneOf(ct)
	for _, c := range ct.GetColumns() {
		if d := c.GetDefault().GetLiteral(); d.HasReal() && d.GetReal() == 0 {
			c.SetDefault(literal(row(0.0)[0]))
		}
	}
	return ct
}

func TestTx_CreateTable_defaults(t *testing.T) {
	// giveBack checks that the tables of all, created in one transaction with a row each, are what
	// the transaction, the commit object, a read, a close and an open, and a replay into an empty cache
	// give back, and what SQLite reads in each cache.
	giveBack := func(t *testing.T, all func() []*s4qlpb.CreateTable) {
		t.Helper()
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		tables := all()
		want := map[string][]string{}
		// The commit object lists all tables, and then their rows.
		var lines, rows []string
		write(t, d, func(tx *core.Tx) {
			for _, ct := range tables {
				is.NotError(t, tx.CreateTable(t.Context(), ct), ct.GetTable())
				got, err := tx.Table(t.Context(), ct.GetTable())
				is.NotError(t, err)
				is.True(t, proto.Equal(storedTable(ct), got), "the table in the transaction differs", ct.GetTable())
				is.Equal(t, describe(storedTable(ct)), describe(got))

				// A row of the default of each column, or an edge of its type where there is none, it is
				// NULL, or it is an operation or a call, which the database does not compute, in the same
				// transaction.
				values := make([]*s4qlpb.Value, len(ct.GetColumns()))
				for i, c := range got.GetColumns() {
					values[i] = c.GetDefault().GetLiteral()
					if !c.GetDefault().HasLiteral() || c.GetDefault().GetLiteral().HasNull() {
						values[i] = edges[c.GetType()][1]
					}
				}
				is.NotError(t, tx.Upsert(t.Context(), ct.GetTable(), values))
				want[describe(storedTable(ct))] = []string{text(values)}
				lines = append(lines, "create "+describe(storedTable(ct)))
				rows = append(rows, fmt.Sprint("upsert ", ct.GetTable(), " ", columnPositions(len(values)), " ", text(values)))
			}
		})
		is.Equal(t, strings.Join(append(lines, rows...), "\n"), strings.Join(w.commits(t)[0], "\n"), "the commit object")
		is.Equal(t, show(want), read(t, d), "what the instance serves")
		r, err := startRead(t, d)
		is.NotError(t, err)
		for _, ct := range tables {
			got, err := r.Table(t.Context(), ct.GetTable())
			is.NotError(t, err)
			is.True(t, proto.Equal(storedTable(ct), got), "the table of a read differs", ct.GetTable())
		}
		is.NotError(t, r.Close(t.Context()))
		is.NotError(t, d.Close(t.Context()))

		again := w.serve(t, "a", core.Options{})
		is.Equal(t, show(want), read(t, again), "what the instance serves after a close and an open")
		write(t, again, func(tx *core.Tx) {
			tables, err := tx.Tables(t.Context())
			is.NotError(t, err)
			for _, got := range tables {
				is.True(t, proto.Equal(storedTable(tableNamed(all(), got.GetTable())), got), "the table after an open differs", got.GetTable())
			}
		})
		is.NotError(t, again.Close(t.Context()))
		replayed := w.serve(t, "b", core.Options{})
		is.Equal(t, show(want), read(t, replayed), "what the instance serves after a replay into an empty cache")
		is.NotError(t, replayed.Close(t.Context()))

		for _, cache := range []string{"a", "b"} {
			_, state, err := cacheDump(filepath.Join(w.dir, cache+".db"))
			is.NotError(t, err)
			is.Equal(t, show(want), show(state), "the cache", cache)
		}
	}

	t.Run("should give back every kind of default exactly, in the transaction, after the commit, after a close and an open, and after a replay into an empty cache, whose SQLite reads each as the same value", func(t *testing.T) {
		giveBack(t, defaultTables)
	})

	t.Run("should give back a default as deep as the commit format allows exactly, as every other default", func(t *testing.T) {
		giveBack(t, deepTables)
	})

	t.Run("should not fill in a default: refuse a row without a value for every column, and store an explicit NULL as NULL", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), withDefault(withDefault(nullableTable(tableOf("t", 1, "k", "v", "w"), 2), 1, 5), 2, 6)))
			is.Error(t, core.ErrInvalid, tx.Upsert(t.Context(), "t", row(1)))
			is.Error(t, core.ErrInvalid, tx.Upsert(t.Context(), "t", row(1, 2)))
			_, err := tx.Insert(t.Context(), "t", row(1), core.Conflict{Any: true})
			is.Error(t, core.ErrInvalid, err)
			is.NotError(t, tx.Upsert(t.Context(), "t", row(1, 2, nil)))
		})
		is.Equal(t, "t(k*0,v=5,w?=6): 1,2,null", read(t, d))
	})

	t.Run("should refuse a default that no column of its type holds with ErrInvalid before anything changes, and go on", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		var other int
		for name, v := range map[string]*s4qlpb.Value{
			"a real for INT":           row(1.0)[0],
			"text for INTEGER":         row("1")[0],
			"an integer for REAL":      row(1)[0],
			"a blob for TEXT":          row([]byte("a"))[0],
			"text for BLOB":            row("a")[0],
			"NaN":                      row(math.NaN())[0],
			"an infinite real":         row(math.Inf(1))[0],
			"text with NUL":            row("a\x00")[0],
			"text that is not UTF-8":   row("\xff")[0],
			"a value of no known kind": {},
			"a NULL of a newer version": func() *s4qlpb.Value {
				v := row(nil)[0]
				v.GetNull().ProtoReflect().SetUnknown([]byte{0x08, 0x01})
				return v
			}(),
		} {
			write(t, d, func(tx *core.Tx) {
				typ := s4qlpb.Type_TYPE_INT
				switch name {
				case "text for INTEGER":
					typ = s4qlpb.Type_TYPE_INTEGER
				case "an integer for REAL", "NaN", "an infinite real":
					typ = s4qlpb.Type_TYPE_REAL
				case "a blob for TEXT", "text with NUL", "text that is not UTF-8":
					typ = s4qlpb.Type_TYPE_TEXT
				case "text for BLOB":
					typ = s4qlpb.Type_TYPE_BLOB
				}
				ct := typedTable("t", s4qlpb.Type_TYPE_INT, typ)
				ct.GetColumns()[1].SetDefault(literal(v))
				err := tx.CreateTable(t.Context(), ct)
				is.Error(t, core.ErrInvalid, err, name)
				_, err = tx.Table(t.Context(), "t")
				is.Error(t, core.ErrNoTable, err, name)
				other++
				is.NotError(t, tx.CreateTable(t.Context(), withDefault(typedTable(fmt.Sprint("u", other), s4qlpb.Type_TYPE_INT, typ), 1, nil)), name)
			})
		}
		is.True(t, !strings.Contains(read(t, d), "t("), "a refused table is there")
	})

	t.Run("should refuse a default that is a tree which a commit object does not hold with ErrInvalid before anything changes, and go on", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		add, hexOf := s4qlpb.Operator_OPERATOR_ADD, s4qlpb.Function_FUNCTION_HEX
		newer := operation(add, constant(1), constant(2))
		newer.ProtoReflect().SetUnknown([]byte{0x20, 0x01})
		var other int
		for name, test := range map[string]struct {
			typ s4qlpb.Type
			e   *s4qlpb.Expression
			why string
		}{
			"an integer tree for REAL":     {s4qlpb.Type_TYPE_REAL, operation(add, constant(1), constant(2)), "is an expression of type integer, which a column of type TYPE_REAL does not hold"},
			"a real tree for INT":          {s4qlpb.Type_TYPE_INT, operation(add, constant(1), constant(0.5)), "is an expression of type real"},
			"a text tree for BLOB":         {s4qlpb.Type_TYPE_BLOB, call(hexOf, constant([]byte{1})), "is an expression of type text"},
			"a text tree for INTEGER":      {s4qlpb.Type_TYPE_INTEGER, goqiteID(), "is an expression of type text"},
			"an operator of a newer s4ql":  {s4qlpb.Type_TYPE_INT, operation(s4qlpb.Operator(99), constant(1), constant(2)), "operator is 99, which this version of s4ql does not know"},
			"a function of a newer s4ql":   {s4qlpb.Type_TYPE_TEXT, call(s4qlpb.Function(99), constant("a")), "function is 99, which this version of s4ql does not know"},
			"a field of a newer s4ql":      {s4qlpb.Type_TYPE_INT, newer, "holds field 4, which this version of s4ql does not know"},
			"no operator":                  {s4qlpb.Type_TYPE_INT, operation(s4qlpb.Operator_OPERATOR_UNSPECIFIED, constant(1)), "has no operator"},
			"no kind":                      {s4qlpb.Type_TYPE_INT, &s4qlpb.Expression{}, "default has no kind"},
			"text as an operand of a sum":  {s4qlpb.Type_TYPE_INT, operation(add, constant(1), constant("1")), "is of type text, which OPERATOR_ADD does not take"},
			"an integer as an argument":    {s4qlpb.Type_TYPE_TEXT, call(hexOf, constant(1)), "is of type integer, which FUNCTION_HEX does not take"},
			"three operands":               {s4qlpb.Type_TYPE_INT, operation(add, constant(1), constant(2), constant(3)), "has 3 operands, and OPERATOR_ADD takes 2"},
			"NULL as an operand":           {s4qlpb.Type_TYPE_INT, operation(add, constant(1), constant(nil)), "is NULL, which only a comparison, a test for NULL, a choice, typeof, and a cast take"},
			"NaN as an operand":            {s4qlpb.Type_TYPE_REAL, operation(add, constant(1.5), constant(math.NaN())), "is a real that is NaN"},
			"text with NUL as an argument": {s4qlpb.Type_TYPE_TEXT, call(hexOf, constant("a\x00")), "is text that holds the character NUL"},
		} {
			write(t, d, func(tx *core.Tx) {
				ct := withExpression(typedTable("t", s4qlpb.Type_TYPE_INT, test.typ), 1, test.e)
				err := tx.CreateTable(t.Context(), ct)
				is.Error(t, core.ErrInvalid, err, name)
				is.True(t, strings.Contains(err.Error(), test.why), name, err.Error())
				_, err = tx.Table(t.Context(), "t")
				is.Error(t, core.ErrNoTable, err, name)
				other++
				is.NotError(t, tx.CreateTable(t.Context(), withDefault(typedTable(fmt.Sprint("u", other), s4qlpb.Type_TYPE_INT, test.typ), 1, nil)), name)
			})
		}
		is.True(t, !strings.Contains(read(t, d), "t("), "a refused table is there")
	})

	t.Run("should refuse a default that is deeper than a commit object holds with ErrInvalid before anything changes, and go on", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		deep := constant(1)
		for range format.MaxExpressionDepth {
			deep = operation(s4qlpb.Operator_OPERATOR_NEGATE, deep)
		}
		// A tree built in memory that no decoder has bounded, which the format refuses before it follows
		// it down, and so before it is marshalled for the cache.
		unbounded := constant(1)
		for range 100_000 {
			unbounded = operation(s4qlpb.Operator_OPERATOR_NEGATE, unbounded)
		}
		var other int
		for name, test := range map[string]struct {
			e   *s4qlpb.Expression
			why string
		}{
			"a tree a node deeper than the limit": {deep, "is deeper than 1000 nodes"},
			"a tree of 100,001 nodes of depth":    {unbounded, "is nested deeper than 2100 messages"},
		} {
			write(t, d, func(tx *core.Tx) {
				err := tx.CreateTable(t.Context(), withExpression(typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT), 1, test.e))
				is.Error(t, core.ErrInvalid, err, name)
				is.True(t, strings.Contains(err.Error(), test.why), name, err.Error())
				_, err = tx.Table(t.Context(), "t")
				is.Error(t, core.ErrNoTable, err, name)
				other++
				is.NotError(t, tx.CreateTable(t.Context(), withDefault(typedTable(fmt.Sprint("u", other), s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT), 1, nil)), name)
			})
		}
		is.True(t, !strings.Contains(read(t, d), "t("), "a refused table is there")
	})

	t.Run("should keep the operand -0.0 of a default that is a tree, which is no value that a column stores", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		ct := withExpression(typedTable("t", s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL), 1, operation(s4qlpb.Operator_OPERATOR_NEGATE, constant(math.Copysign(0, -1))))
		transact(t, d, createWith(ct))
		is.Equal(t, "create t(c0*0:real,c1:real=negate(r-0))", w.commits(t)[0][0])
		is.NotError(t, d.Close(t.Context()))
		for _, cache := range []string{"a", "b"} {
			again := w.serve(t, cache, core.Options{})
			write(t, again, func(tx *core.Tx) {
				got, err := tx.Table(t.Context(), "t")
				is.NotError(t, err)
				is.True(t, math.Signbit(got.GetColumns()[1].GetDefault().GetOperation().GetOperands()[0].GetLiteral().GetReal()), "the operand lost its sign", cache)
			})
			is.NotError(t, again.Close(t.Context()))
		}
	})

	t.Run("should take a default of -0.0 as 0.0, which is what a column stores for it, commit 0.0, and leave the table it is handed as it is", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		ct := withDefault(typedTable("t", s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL), 1, math.Copysign(0, -1))
		ct.GetColumns()[0].SetDefault(literal(row(math.Copysign(0, -1))[0]))
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), ct))
			got, err := tx.Table(t.Context(), "t")
			is.NotError(t, err)
			for _, c := range got.GetColumns() {
				is.True(t, !math.Signbit(c.GetDefault().GetLiteral().GetReal()), "the default has the sign of -0.0")
			}
		})
		is.True(t, math.Signbit(ct.GetColumns()[1].GetDefault().GetLiteral().GetReal()), "the table that was handed in changed")
		is.Equal(t, "create t(c0*0:real=r0,c1:real=r0)", w.commits(t)[0][0])
		is.Equal(t, "t(c0*0:real=r0,c1:real=r0): ", read(t, d))
	})

	t.Run("should keep a default of its own, apart from the table it is handed and the table it gives", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		ct := withDefault(tableOf("t", 1, "k", "v"), 1, 5)
		write(t, d, func(tx *core.Tx) {
			is.NotError(t, tx.CreateTable(t.Context(), ct))
			ct.GetColumns()[1].GetDefault().GetLiteral().SetInteger(6)
			got, err := tx.Table(t.Context(), "t")
			is.NotError(t, err)
			is.Equal(t, int64(5), got.GetColumns()[1].GetDefault().GetLiteral().GetInteger())
			got.GetColumns()[1].GetDefault().GetLiteral().SetInteger(7)
			got, err = tx.Table(t.Context(), "t")
			is.NotError(t, err)
			is.Equal(t, int64(5), got.GetColumns()[1].GetDefault().GetLiteral().GetInteger())
		})
		is.Equal(t, "create t(k*0,v=5)", w.commits(t)[0][0])
	})

	t.Run("should take a table whose statement in the cache is as long as the length limit by its default, of text, of text of quotes, and of a blob, and refuse it a byte longer with ErrInvalid", func(t *testing.T) {
		const limit = 1000
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{LengthLimit: limit})
		shapes := map[string]func(n int) *s4qlpb.CreateTable{
			"text": func(n int) *s4qlpb.CreateTable {
				return withDefault(typedTable("t_text", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT), 1, strings.Repeat("x", n))
			},
			// Each single quote is two bytes in the literal, so the text ends with an x for an odd n.
			"quotes": func(n int) *s4qlpb.CreateTable {
				return withDefault(nullableTable(typedTable("t_quotes", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT), 1), 0, strings.Repeat("'", n/2)+strings.Repeat("x", n%2))
			},
			"blob": func(n int) *s4qlpb.CreateTable {
				return withDefault(typedTable("t_blob", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_BLOB), 1, []byte(strings.Repeat("\xff", n)))
			},
			// A tree is declared as its bytes in hexadecimal, so each byte of its text is two.
			"tree": func(n int) *s4qlpb.CreateTable {
				return withExpression(typedTable("t_tree", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT), 1, call(s4qlpb.Function_FUNCTION_LOWER, constant(strings.Repeat("x", n))))
			},
		}
		want := map[string][]string{}
		for name, shape := range shapes {
			// accepted reports whether a create table of the shape with n units in its default is taken,
			// in a transaction that is rolled back.
			accepted := func(n int) bool {
				tx, err := d.Begin(t.Context())
				is.NotError(t, err)
				defer func() { is.NotError(t, tx.Rollback(t.Context())) }()
				err = tx.CreateTable(t.Context(), shape(n))
				if err != nil {
					is.Error(t, core.ErrInvalid, err, name)
					is.Error(t, core.ErrTooLongForCache, err, name)
					is.True(t, strings.Contains(err.Error(), fmt.Sprint("where the limit is ", limit)), err.Error())
				}
				return err == nil
			}
			lo, hi := 0, limit
			is.True(t, accepted(lo), name)
			is.True(t, !accepted(hi), name)
			for hi-lo > 1 {
				if mid := (lo + hi) / 2; accepted(mid) {
					lo = mid
				} else {
					hi = mid
				}
			}
			ct := shape(lo)
			write(t, d, func(tx *core.Tx) {
				is.NotError(t, tx.CreateTable(t.Context(), ct))
				got, err := tx.Table(t.Context(), ct.GetTable())
				is.NotError(t, err)
				is.True(t, proto.Equal(ct, got), "the table at the limit differs", name)
			})
			want[describe(ct)] = []string{}

			// The statement as SQLite keeps it is as long as the limit.
			c, err := sqlite.Open(filepath.Join(w.dir, "a.db"))
			is.NotError(t, err)
			s, err := c.Prepare("select length(cast(sql as blob)) from sqlite_schema where name = ?")
			is.NotError(t, err)
			is.NotError(t, s.BindText(1, ct.GetTable()))
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok, name)
			if name == "tree" {
				// A byte more of the text is two bytes more of the statement, and more where a length in
				// the bytes of the tree takes a byte more, so the longest that fits can end short of
				// the limit.
				is.True(t, s.ColumnInt64(0) <= limit && s.ColumnInt64(0) > limit-8, name, s.ColumnInt64(0))
			} else {
				is.Equal(t, int64(limit), s.ColumnInt64(0), name)
			}
			is.NotError(t, s.Finalize())
			is.NotError(t, c.Close())
		}
		is.Equal(t, show(want), read(t, d))
		is.NotError(t, d.Close(t.Context()))
		again := w.serve(t, "a", core.Options{LengthLimit: limit})
		is.Equal(t, show(want), read(t, again), "after a close and an open")
		is.NotError(t, again.Close(t.Context()))
		is.Equal(t, show(want), read(t, w.serve(t, "b", core.Options{LengthLimit: limit})), "after a replay into an empty cache")
	})
}

// tableNamed is the table of the given name among tables, or nil.
func tableNamed(tables []*s4qlpb.CreateTable, name string) *s4qlpb.CreateTable {
	for _, ct := range tables {
		if ct.GetTable() == name {
			return ct
		}
	}
	return nil
}

func TestOpen_cache_defaults(t *testing.T) {
	t.Run("should refuse a cache of version 3, made before defaults, one of version 4, made before defaults that are trees, one of version 5, made before constraints of uniqueness, one of version 6, made before foreign keys, one of version 7, made before the counts of the log, and one of version 8, made before the action of a foreign key for an update, and leave it as it is", func(t *testing.T) {
		is.Equal(t, 9, core.CacheVersion)
		for _, version := range []int64{3, 4, 5, 6, 7, 8} {
			w := newWorld(t)
			d := w.serve(t, "a", core.Options{})
			transact(t, d, createWith(nullableTable(tableOf("t1", 1, "k", "v"), 1)), upsert("t1", 1, nil))
			is.NotError(t, d.Close(t.Context()))
			path := filepath.Join(w.dir, "a.db")
			c, err := sqlite.Open(path)
			is.NotError(t, err)
			is.NotError(t, c.Exec(fmt.Sprint("update s4ql_cache set version = ", version)))
			is.NotError(t, c.Close())
			before, err := os.ReadFile(path)
			is.NotError(t, err)

			_, err = core.Open(t.Context(), w.host, w.client(), path, "db", core.Options{})
			is.Error(t, core.ErrCacheVersion, err)
			is.True(t, strings.Contains(err.Error(), fmt.Sprint("it has version ", version, ", and this version of s4ql reads version 9")), err.Error())
			is.Equal(t, version, cacheVersion(t, path))
			after, err := os.ReadFile(path)
			is.NotError(t, err)
			is.True(t, string(before) == string(after), "the open changed the main file of the cache")
		}
	})

	t.Run("should declare each default in the cache in one form, and a column that takes NULL without not null", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		ct := typedTable("t", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT)
		for i, v := range []any{math.MinInt64, 12, -1.5e-300, "it's", []byte{0xab, 0}, nil, 1.0} {
			withDefault(ct, i, v)
		}
		nullableTable(ct, 5, 7)
		// A key of two columns, which a key of its own declares, and whose columns, which never take
		// NULL, are not declared not null.
		u := withDefault(typedTable("u", s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_REAL), 1, "k")
		u.SetPrimaryKey([]uint32{1, 0})
		// A default that is an operation or a call, on the key, on a column that does not take NULL, and
		// on one that does: `'m_' || lower(hex(x'00ff'))` and 1 + 2, as the bytes of their trees.
		sum := operation(s4qlpb.Operator_OPERATOR_ADD, constant(1), constant(2))
		x := withExpression(withExpression(withExpression(nullableTable(typedTable("x", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT), 2), 0, goqiteID()), 1, sum), 2, sum)
		transact(t, d, createWith(ct), createWith(u), createWith(x))
		is.NotError(t, d.Close(t.Context()))

		c, err := sqlite.Open(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		for name, want := range map[string]string{
			"t": `CREATE TABLE "t" ("c0" int primary key default -9223372036854775808, "c1" integer not null default 12, "c2" real not null default -1.5e-300, "c3" text not null default 'it''s', "c4" blob not null default x'ab00', "c5" int default null, "c6" real not null default 1e+00, "c7" text) strict, without rowid`,
			"u": `CREATE TABLE "u" ("c0" int, "c1" text default 'k', "c2" real not null, primary key ("c1", "c0")) strict, without rowid`,
			"x": `CREATE TABLE "x" ("c0" text primary key default (abs(-9223372036854775808) || x'121e080612060a041a026d5f12121a100801120c1a0a080212060a04220200ff'), ` +
				`"c1" int not null default (abs(-9223372036854775808) || x'120e080212040a02080212040a020804'), "c2" int default (abs(-9223372036854775808) || x'120e080212040a02080212040a020804')) strict, without rowid`,
		} {
			s, err := c.Prepare("select sql from sqlite_schema where name = ?")
			is.NotError(t, err)
			is.NotError(t, s.BindText(1, name))
			ok, err := s.Step()
			is.NotError(t, err)
			is.True(t, ok)
			is.Equal(t, want, s.ColumnText(0))
			is.NotError(t, s.Finalize())
		}
	})

	t.Run("should declare a default that is a tree so that SQLite takes a row that names every column, as the cache writes it, and fails where it would compute the default", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})
		sum := operation(s4qlpb.Operator_OPERATOR_ADD, constant(1), constant(2))
		x := withExpression(withExpression(withExpression(nullableTable(typedTable("x", s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INT), 2), 0, goqiteID()), 1, sum), 2, sum)
		transact(t, d, createWith(x), upsert("x", "a", 1, nil))
		is.NotError(t, d.Close(t.Context()))

		c, err := sqlite.Open(filepath.Join(w.dir, "a.db"))
		is.NotError(t, err)
		defer func() { is.NotError(t, c.Close()) }()
		is.NotError(t, c.Exec(`begin`))
		// Every column named, with no NULL where the column takes none: also with "or replace", for
		// which SQLite compiles the default of each column that does not take NULL into the statement.
		is.NotError(t, c.Exec(`insert or replace into "x" ("c0", "c1", "c2") values ('a', 2, 3)`))
		is.NotError(t, c.Exec(`insert into "x" ("c0", "c1", "c2") values ('b', 2, null)`))
		is.NotError(t, c.Exec(`update "x" set "c1" = 5 where "c0" = 'b'`))
		for _, statement := range []string{
			// A column left out: the key, the column that does not take NULL, and the one that does.
			`insert into "x" ("c1", "c2") values (1, 1)`,
			`insert into "x" ("c0", "c2") values ('c', 1)`,
			`insert into "x" ("c0", "c1") values ('c', 1)`,
			`insert or replace into "x" ("c0", "c1") values ('c', 1)`,
			// A NULL where the column takes none, which "or replace" replaces with the default.
			`insert or replace into "x" ("c0", "c1", "c2") values ('c', null, 1)`,
			`insert or replace into "x" ("c0", "c1", "c2") values (null, 1, 1)`,
		} {
			err := c.Exec(statement)
			is.True(t, err != nil && strings.Contains(err.Error(), "integer overflow"), statement, fmt.Sprint(err))
		}
		is.NotError(t, c.Exec(`rollback`))
	})
}
