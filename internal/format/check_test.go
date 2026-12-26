package format_test

import (
	"bytes"
	"errors"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func assertRefusal(t *testing.T, err, wantCause error, wantWhy string) {
	t.Helper()
	is.Error(t, wantCause, err)
	for _, other := range []error{format.ErrMalformed, format.ErrNewerVersion, format.ErrNameMismatch} {
		is.True(t, other == wantCause || !errors.Is(err, other), "error also wraps "+other.Error()+": "+errorString(err))
	}
	is.True(t, strings.Contains(errorString(err), wantWhy), "got "+errorString(err)+", want substring "+wantWhy)
}

func TestCheckCreateTable(t *testing.T) {
	t.Run("should accept a valid create table", func(t *testing.T) {
		is.NotError(t, format.CheckCreateTable(exampleCreateTable()))

		ct := withDefault(
			nullable(createTypedTable("m", []string{"k", "a", "b"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_REAL}, []uint32{0}), 1),
			1, text("hello"),
		).GetCreateTable()
		is.NotError(t, format.CheckCreateTable(ct))
	})

	tests := []struct {
		name  string
		ct    *s4qlpb.CreateTable
		cause error
		why   string
	}{
		{
			name:  "should refuse nil as malformed without kind",
			ct:    nil,
			cause: format.ErrMalformed,
			why:   "malformed: change has no kind",
		},
		{
			name:  "should refuse an empty table name",
			ct:    createTable("", []string{"a"}, []uint32{0}).GetCreateTable(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_table.table is empty",
		},
		{
			name:  "should refuse a table without columns",
			ct:    createTable("t", nil, []uint32{0}).GetCreateTable(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_table has no columns",
		},
		{
			name:  "should refuse duplicate column names ignoring ASCII case",
			ct:    createTable("t", []string{"a", "A"}, []uint32{0}).GetCreateTable(),
			cause: format.ErrMalformed,
			why:   `malformed: change.create_table.columns[1] has the name "A", as column 0 does`,
		},
		{
			name: "should refuse a column of TYPE_UNSPECIFIED",
			ct: func() *s4qlpb.CreateTable {
				ct := createTable("t", []string{"a"}, []uint32{0}).GetCreateTable()
				ct.GetColumns()[0].SetType(s4qlpb.Type_TYPE_UNSPECIFIED)
				return ct
			}(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_table.columns[0] has no type",
		},
		{
			name: "should refuse a primary-key column that takes NULL",
			ct: func() *s4qlpb.CreateTable {
				ct := createTable("t", []string{"a", "b"}, []uint32{1}).GetCreateTable()
				ct.GetColumns()[1].SetNullable(true)
				return ct
			}(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_table.primary_key[0] is column 1, which takes NULL",
		},
		{
			name:  "should refuse a default that is -0.0",
			ct:    withDefault(everyType(), 2, realValue(math.Copysign(0, -1))).GetCreateTable(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_table.columns[2].default.literal is a real that is -0.0",
		},
		{
			name: "should refuse a column of an unknown type as needing a newer version",
			ct: func() *s4qlpb.CreateTable {
				ct := createTable("t", []string{"a"}, []uint32{0}).GetCreateTable()
				ct.GetColumns()[0].SetType(s4qlpb.Type(6))
				return ct
			}(),
			cause: format.ErrNewerVersion,
			why:   "change.create_table.columns[0].type is 6, which this version of s4ql does not know",
		},
		{
			name:  "should refuse an unknown field on create table as needing a newer version",
			ct:    withUnknown(createTable("t", []string{"a"}, []uint32{0}).GetCreateTable(), 9, protowire.VarintType),
			cause: format.ErrNewerVersion,
			why:   "change.create_table holds field 9, which this version of s4ql does not know",
		},
		{
			name: "should refuse an unknown field on a column as needing a newer version",
			ct: func() *s4qlpb.CreateTable {
				ct := createTable("t", []string{"a"}, []uint32{0}).GetCreateTable()
				withUnknown(ct.GetColumns()[0], 8, protowire.VarintType)
				return ct
			}(),
			cause: format.ErrNewerVersion,
			why:   "change.create_table.columns[0] holds field 8, which this version of s4ql does not know",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assertRefusal(t, format.CheckCreateTable(test.ct), test.cause, test.why)
		})
	}
}

func TestCheckAddColumn(t *testing.T) {
	t.Run("should accept a column with a default, without one, and with a default that is computed", func(t *testing.T) {
		for _, dflt := range []*s4qlpb.Expression{nil, literal(text("a")), literal(null()), goqiteID()} {
			is.NotError(t, format.CheckAddColumn(addColumn("t", "c", s4qlpb.Type_TYPE_TEXT, dflt).GetAddColumn()))
		}
	})

	t.Run("should refuse nil, no column, and a default of another type as malformed", func(t *testing.T) {
		assertRefusal(t, format.CheckAddColumn(nil), format.ErrMalformed, "malformed: change has no kind")
		assertRefusal(t, format.CheckAddColumn(s4qlpb.AddColumn_builder{Table: new("t")}.Build()), format.ErrMalformed, "malformed: change.add_column has no column")
		assertRefusal(t, format.CheckAddColumn(addColumn("t", "c", s4qlpb.Type_TYPE_INT, literal(text("a"))).GetAddColumn()), format.ErrMalformed, "change.add_column.column.default")
	})
}

func TestCheckRenameColumn(t *testing.T) {
	t.Run("should accept a position and a name, also the first position, and refuse nil and no position as malformed", func(t *testing.T) {
		is.NotError(t, format.CheckRenameColumn(renameColumn("t", 0, "b").GetRenameColumn()))
		assertRefusal(t, format.CheckRenameColumn(nil), format.ErrMalformed, "malformed: change has no kind")
		assertRefusal(t, format.CheckRenameColumn(s4qlpb.RenameColumn_builder{Table: new("t"), Name: new("b")}.Build()), format.ErrMalformed, "malformed: change.rename_column has no column")
	})
}

func TestCheckRenameTable(t *testing.T) {
	t.Run("should accept another name, and refuse nil and the same name as malformed", func(t *testing.T) {
		is.NotError(t, format.CheckRenameTable(renameTable("æ", "Æ").GetRenameTable()))
		assertRefusal(t, format.CheckRenameTable(nil), format.ErrMalformed, "malformed: change has no kind")
		assertRefusal(t, format.CheckRenameTable(renameTable("t", "T").GetRenameTable()), format.ErrMalformed, `malformed: change.rename_table gives the table "t" its own name, "T"`)
	})
}

func TestCheckCreateIndex(t *testing.T) {
	t.Run("should accept a valid create index", func(t *testing.T) {
		is.NotError(t, format.CheckCreateIndex(createIndex("i", "t", descending(1), ascending(0)).GetCreateIndex()))
	})

	tests := []struct {
		name  string
		ci    *s4qlpb.CreateIndex
		cause error
		why   string
	}{
		{
			name:  "should refuse nil as malformed without kind",
			ci:    nil,
			cause: format.ErrMalformed,
			why:   "malformed: change has no kind",
		},
		{
			name:  "should refuse an empty index name",
			ci:    createIndex("", "t", ascending(0)).GetCreateIndex(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_index.index is empty",
		},
		{
			name:  "should refuse an empty table name",
			ci:    createIndex("i", "", ascending(0)).GetCreateIndex(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_index.table is empty",
		},
		{
			name:  "should refuse an index with the name of its table ignoring ASCII case",
			ci:    createIndex("T", "t", ascending(0)).GetCreateIndex(),
			cause: format.ErrMalformed,
			why:   `malformed: change.create_index.index "T" is the name of its table`,
		},
		{
			name:  "should refuse an index without columns",
			ci:    createIndex("i", "t").GetCreateIndex(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_index has no columns",
		},
		{
			name:  "should refuse an index column without a position",
			ci:    createIndex("i", "t", &s4qlpb.IndexColumn{}).GetCreateIndex(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_index.columns[0] has no column",
		},
		{
			name:  "should refuse an index that lists a column twice",
			ci:    createIndex("i", "t", ascending(3), descending(3)).GetCreateIndex(),
			cause: format.ErrMalformed,
			why:   "malformed: change.create_index.columns[1] lists column 3 twice",
		},
		{
			name:  "should refuse an unknown field on create index as needing a newer version",
			ci:    withUnknown(createIndex("i", "t", ascending(0)).GetCreateIndex(), 9, protowire.VarintType),
			cause: format.ErrNewerVersion,
			why:   "change.create_index holds field 9, which this version of s4ql does not know",
		},
		{
			name:  "should refuse an unknown field on an index column as needing a newer version",
			ci:    createIndex("i", "t", withUnknown(ascending(0), 7, protowire.VarintType)).GetCreateIndex(),
			cause: format.ErrNewerVersion,
			why:   "change.create_index.columns[0] holds field 7, which this version of s4ql does not know",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assertRefusal(t, format.CheckCreateIndex(test.ci), test.cause, test.why)
		})
	}
}

func TestCheckAnnotation(t *testing.T) {
	t.Run("should accept a valid annotation", func(t *testing.T) {
		is.NotError(t, format.CheckAnnotation(statement("select 1")))
		is.NotError(t, format.CheckAnnotation(statement("")))
	})

	tests := []struct {
		name  string
		a     *s4qlpb.Annotation
		cause error
		why   string
	}{
		{
			name:  "should refuse nil as malformed without kind",
			a:     nil,
			cause: format.ErrMalformed,
			why:   "malformed: annotation has no kind",
		},
		{
			name:  "should refuse an annotation without kind",
			a:     &s4qlpb.Annotation{},
			cause: format.ErrMalformed,
			why:   "malformed: annotation has no kind",
		},
		{
			name:  "should refuse invalid UTF-8 SQL",
			a:     statement("select '\xff'"),
			cause: format.ErrMalformed,
			why:   "malformed: annotation.statement.sql is not valid UTF-8",
		},
		{
			name:  "should refuse an unknown field on annotation as needing a newer version",
			a:     withUnknown(&s4qlpb.Annotation{}, 2, protowire.BytesType),
			cause: format.ErrNewerVersion,
			why:   "annotation holds field 2, which this version of s4ql does not know",
		},
		{
			name: "should refuse an unknown field on statement as needing a newer version",
			a: func() *s4qlpb.Annotation {
				a := statement("select 1")
				withUnknown(a.GetStatement(), 3, protowire.VarintType)
				return a
			}(),
			cause: format.ErrNewerVersion,
			why:   "annotation.statement holds field 3, which this version of s4ql does not know",
		},
		{
			name:  "should refuse a statement with parameters as needing a newer version",
			a:     oldStatement("select ?", integer(1)),
			cause: format.ErrNewerVersion,
			why:   "annotation.statement holds field 2",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assertRefusal(t, format.CheckAnnotation(test.a), test.cause, test.why)
		})
	}
}

func TestUnmarshalDefault(t *testing.T) {
	t.Run("should read back what MarshalExpression writes, for a literal alone and for a tree", func(t *testing.T) {
		tests := []struct {
			typ s4qlpb.Type
			e   *s4qlpb.Expression
		}{
			{typ: s4qlpb.Type_TYPE_TEXT, e: goqiteID()},
			{typ: s4qlpb.Type_TYPE_INT, e: chain(format.MaxExpressionDepth)},
			{typ: s4qlpb.Type_TYPE_INTEGER, e: operation(negate, wide(9_999))},
			{typ: s4qlpb.Type_TYPE_REAL, e: operation(divide, literal(realValue(math.Copysign(0, -1))), literal(integer(3)))},
			{typ: s4qlpb.Type_TYPE_BLOB, e: literal(blob([]byte{0, 0xff}))},
			{typ: s4qlpb.Type_TYPE_BLOB, e: literal(null())},
			{typ: s4qlpb.Type_TYPE_REAL, e: literal(realValue(0.5))},
		}
		for _, test := range tests {
			b, err := format.MarshalExpression(test.e)
			is.NotError(t, err)
			again, err := format.MarshalExpression(test.e)
			is.NotError(t, err)
			is.True(t, bytes.Equal(b, again), "the same expression is other bytes the second time")

			got, err := format.UnmarshalDefault(test.typ, b)
			is.NotError(t, err)
			is.True(t, proto.Equal(test.e, got), "the expression differs")
		}
	})

	marshal := func(e *s4qlpb.Expression) []byte {
		b, err := format.MarshalExpression(e)
		if err != nil {
			panic(err)
		}
		return b
	}
	tests := []struct {
		name  string
		typ   s4qlpb.Type
		b     []byte
		cause error
		why   string
	}{
		{name: "should refuse no bytes as a default without a kind", typ: s4qlpb.Type_TYPE_INT, b: nil, cause: format.ErrMalformed, why: "malformed: default has no kind"},
		{name: "should refuse bytes that are not Protocol Buffers", typ: s4qlpb.Type_TYPE_INT, b: []byte{0x0a, 0x05}, cause: format.ErrMalformed, why: "malformed: default: "},
		{name: "should refuse a tree of another type than the column", typ: s4qlpb.Type_TYPE_BLOB, b: marshal(goqiteID()), cause: format.ErrMalformed,
			why: "malformed: default is an expression of type text, which a column of type TYPE_BLOB does not hold"},
		{name: "should refuse a literal of another type than the column", typ: s4qlpb.Type_TYPE_REAL, b: marshal(literal(integer(1))), cause: format.ErrMalformed,
			why: "malformed: default.literal is a value of kind integer, which a column of type TYPE_REAL does not hold"},
		{name: "should refuse a literal alone that is -0.0", typ: s4qlpb.Type_TYPE_REAL, b: marshal(literal(realValue(math.Copysign(0, -1)))), cause: format.ErrMalformed,
			why: "malformed: default.literal is a real that is -0.0"},
		{name: "should refuse a function it does not know as newer", typ: s4qlpb.Type_TYPE_TEXT, b: marshal(call(unknownFunction, literal(text("a")))), cause: format.ErrNewerVersion,
			why: "default.call.function is 36, which this version of s4ql does not know"},
		{name: "should refuse an operator it does not know as newer", typ: s4qlpb.Type_TYPE_INT, b: marshal(operation(unknownOperator, literal(integer(1)))), cause: format.ErrNewerVersion,
			why: "default.operation.operator is 20, which this version of s4ql does not know"},
		{name: "should refuse a node of a kind it does not know as newer", typ: s4qlpb.Type_TYPE_INT, b: marshal(withUnknown(&s4qlpb.Expression{}, 4, protowire.BytesType)), cause: format.ErrNewerVersion,
			why: "default holds field 4, which this version of s4ql does not know"},
		{name: "should refuse a tree of 1001 nodes of depth", typ: s4qlpb.Type_TYPE_INT, b: marshal(chain(format.MaxExpressionDepth + 1)), cause: format.ErrMalformed, why: "is deeper than 1000 nodes"},
		{name: "should refuse a tree of 10,001 nodes", typ: s4qlpb.Type_TYPE_INT, b: marshal(wide(10_001)), cause: format.ErrMalformed, why: "is node 10001 of its tree, above the limit of 10000"},
		{name: "should refuse a tree for a column without a type", typ: s4qlpb.Type_TYPE_UNSPECIFIED, b: marshal(chain(2)), cause: format.ErrMalformed, why: "which a column of type TYPE_UNSPECIFIED does not hold"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := format.UnmarshalDefault(test.typ, test.b)
			assertRefusal(t, err, test.cause, test.why)
		})
	}

	t.Run("should refuse a tree built in memory that is nested deeper than a reader decodes, before it follows it down, and never such a tree that it decodes", func(t *testing.T) {
		err := format.CheckCreateTable(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, chain(100_000)).GetCreateTable())
		assertRefusal(t, err, format.ErrMalformed, "is nested deeper than 2100 messages")
		// A chain of depth d is 2d messages deep, with the Value of its literal, so the decoder takes
		// one 50 nodes deeper than the bound, and the bound refuses it.
		for depth := format.MaxExpressionDepth + 1; depth <= format.MaxExpressionDepth+50; depth++ {
			_, err := format.UnmarshalDefault(s4qlpb.Type_TYPE_INT, marshal(chain(depth)))
			assertRefusal(t, err, format.ErrMalformed, "is deeper than 1000 nodes")
		}
	})

	t.Run("should name the outer and the inner fields of the path of a refusal deep in a tree, and count those between", func(t *testing.T) {
		_, err := format.UnmarshalDefault(s4qlpb.Type_TYPE_INT, marshal(chain(format.MaxExpressionDepth+1)))
		step := ".operation.operands[0]"
		want := "malformed: default" + strings.Repeat(step, 3) + ".operation.<1985 more>" + strings.Repeat(step, 4) + " is deeper than 1000 nodes"
		is.Equal(t, want, errorString(err))
	})
}
