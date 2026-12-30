package format_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

var testCommitTime = time.Date(2026, 11, 12, 12, 0, 0, 123_456_789, time.UTC)

// testRandom is the random value of the commit objects of the tests.
var testRandom = format.Random{0xc3, 0x1f, 0x8a, 0x52, 0x07, 0xe6, 0x94, 0x3b, 0xd0, 0x6e, 0x21, 0xaf, 0x75, 0x48, 0xb9, 0x0c}

func TestCommitWriter(t *testing.T) {
	t.Run("should write the bytes of one commit object message, and its name", func(t *testing.T) {
		var b bytes.Buffer
		name := writeExample(t, &b)
		is.Equal(t, format.Name(sha256.Sum256(b.Bytes())), name)

		var whole s4qlpb.CommitObject
		is.NotError(t, proto.Unmarshal(b.Bytes(), &whole))
		is.Equal(t, 12, len(whole.GetChanges()))
		is.Equal(t, 2, len(whole.GetAnnotations()))

		again, err := proto.MarshalOptions{Deterministic: true}.Marshal(&whole)
		is.NotError(t, err)
		is.True(t, bytes.Equal(b.Bytes(), again), "the whole message marshals to other bytes")

		again, err = proto.Marshal(&whole)
		is.NotError(t, err)
		is.True(t, bytes.Equal(b.Bytes(), again), "the whole message marshals to other bytes without determinism")
	})

	t.Run("should write the same bytes for the same commit object", func(t *testing.T) {
		var b1, b2 bytes.Buffer
		writeExample(t, &b1)
		writeExample(t, &b2)
		is.True(t, bytes.Equal(b1.Bytes(), b2.Bytes()), "bytes differ")
	})

	t.Run("should write what the reader reads back, with the header first", func(t *testing.T) {
		var b bytes.Buffer
		name := writeExample(t, &b)
		h, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, uint32(0), h.GetVersion())
		is.True(t, testCommitTime.Equal(h.GetCommitTime().AsTime()), "commit time differs")
		parent := sha256.Sum256([]byte("parent"))
		is.True(t, bytes.Equal(parent[:], h.GetParent()), "parent differs")
		is.True(t, bytes.Equal(testRandom[:], h.GetRandom()), "random value differs")

		is.Equal(t, 14, len(items))
		is.True(t, proto.Equal(renameTable("t", "u"), items[0].change), "rename table differs")
		is.True(t, proto.Equal(renameColumn("u", 1, "v"), items[1].change), "rename column differs")
		is.True(t, proto.Equal(exampleCreateTable(), items[2].change.GetCreateTable()), "create table differs")
		is.True(t, proto.Equal(dropColumn("u", 2), items[3].change), "drop column differs")
		is.True(t, proto.Equal(upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1), text("a")}, []*s4qlpb.Value{integer(2), null()}), items[4].change), "first upsert differs")
		is.True(t, proto.Equal(upsertRows("t", []uint32{1, 0}, []*s4qlpb.Value{blob([]byte{1}), integer(3)}), items[5].change), "upsert with other columns differs")
		is.True(t, proto.Equal(deleteRows("t", []*s4qlpb.Value{integer(1)}, []*s4qlpb.Value{integer(2)}), items[6].change), "delete differs")
		is.True(t, proto.Equal(upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(4)}), items[7].change), "upsert after delete differs")
		is.True(t, proto.Equal(dropTable("t"), items[8].change), "drop differs")
		is.True(t, proto.Equal(createIndex("u_v", "u", descending(1), ascending(0)), items[9].change), "create index differs")
		is.True(t, proto.Equal(dropIndex("u_w"), items[10].change), "drop index differs")
		is.True(t, proto.Equal(addColumn("u", "w", s4qlpb.Type_TYPE_INT, literal(integer(1))), items[11].change), "add column differs")
		is.True(t, proto.Equal(statement("insert into t values (?, ?)"), items[12].annotation), "first annotation differs")
		is.True(t, proto.Equal(statement("drop table t"), items[13].annotation), "second annotation differs")
	})

	t.Run("should write other bytes and another name for another random value, and nothing else different", func(t *testing.T) {
		write := func(random format.Random) ([]byte, format.Name) {
			var b bytes.Buffer
			w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, random)
			is.NotError(t, err)
			is.NotError(t, w.DropTable("t"))
			name, err := w.Close()
			is.NotError(t, err)
			return b.Bytes(), name
		}
		other := testRandom
		other[15] ^= 1
		b1, name1 := write(testRandom)
		b2, name2 := write(other)
		is.True(t, !bytes.Equal(b1, b2), "the bytes are the same")
		is.True(t, name1 != name2, "the names are the same")

		h, items, err := readAll(b2, name2)
		is.NotError(t, err)
		is.True(t, bytes.Equal(other[:], h.GetRandom()), "random value differs")
		is.Equal(t, 1, len(items))
		is.True(t, proto.Equal(dropTable("t"), items[0].change), "change differs")
	})

	t.Run("should write the zero random value, which is 16 bytes like any other", func(t *testing.T) {
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, format.Random{})
		is.NotError(t, err)
		name, err := w.Close()
		is.NotError(t, err)
		h, _, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, 16, len(h.GetRandom()))
	})

	t.Run("should write a commit object with only a header", func(t *testing.T) {
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		name, err := w.Close()
		is.NotError(t, err)
		h, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.True(t, bytes.Equal(format.EmptyLog[:], h.GetParent()), "parent is not the empty log")
		is.Equal(t, 0, len(items))
	})

	t.Run("should keep the rows in order, and start a new batch for a new table or new columns", func(t *testing.T) {
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		is.NotError(t, w.UpsertRow("a", []uint32{0}, []*s4qlpb.Value{integer(1)}))
		is.NotError(t, w.UpsertRow("a", []uint32{0}, []*s4qlpb.Value{integer(2)}))
		is.NotError(t, w.UpsertRow("b", []uint32{0}, []*s4qlpb.Value{integer(3)}))
		is.NotError(t, w.UpsertRow("a", []uint32{0}, []*s4qlpb.Value{integer(4)}))
		is.NotError(t, w.UpsertRow("a", []uint32{0, 1}, []*s4qlpb.Value{integer(5), integer(6)}))
		is.NotError(t, w.DeleteRow("a", []*s4qlpb.Value{integer(1)}))
		is.NotError(t, w.DeleteRow("b", []*s4qlpb.Value{integer(3)}))
		is.NotError(t, w.DeleteRow("b", []*s4qlpb.Value{integer(4)}))
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		want := []*s4qlpb.Change{
			upsertRows("a", []uint32{0}, []*s4qlpb.Value{integer(1)}, []*s4qlpb.Value{integer(2)}),
			upsertRows("b", []uint32{0}, []*s4qlpb.Value{integer(3)}),
			upsertRows("a", []uint32{0}, []*s4qlpb.Value{integer(4)}),
			upsertRows("a", []uint32{0, 1}, []*s4qlpb.Value{integer(5), integer(6)}),
			deleteRows("a", []*s4qlpb.Value{integer(1)}),
			deleteRows("b", []*s4qlpb.Value{integer(3)}, []*s4qlpb.Value{integer(4)}),
		}
		is.Equal(t, len(want), len(items))
		for i := range want {
			is.True(t, proto.Equal(want[i], items[i].change), want[i].String())
		}
	})

	t.Run("should make batches of about one MiB", func(t *testing.T) {
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		value := strings.Repeat("x", 1000)
		const rows = 3000
		for i := range rows {
			is.NotError(t, w.UpsertRow("t", []uint32{0, 1}, []*s4qlpb.Value{integer(int64(i)), text(value)}))
		}
		for range rows {
			is.NotError(t, w.DeleteRow("t", []*s4qlpb.Value{text(value)}))
		}
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		var upserted, deleted int
		var upsertSizes, deleteSizes []int
		for _, item := range items {
			size := proto.Size(item.change)
			is.True(t, size <= 1<<20+100, "batch is above one MiB")
			if ur := item.change.GetUpsertRows(); ur != nil {
				for _, row := range ur.GetRows() {
					is.Equal(t, int64(upserted), row.GetValues()[0].GetInteger())
					upserted++
				}
				upsertSizes = append(upsertSizes, size)
			} else {
				deleted += len(item.change.GetDeleteRows().GetPrimaryKeys())
				deleteSizes = append(deleteSizes, size)
			}
		}
		is.Equal(t, rows, upserted)
		is.Equal(t, rows, deleted)
		is.Equal(t, 3, len(upsertSizes))
		is.Equal(t, 3, len(deleteSizes))
		for _, size := range append(upsertSizes[:2], deleteSizes[:2]...) {
			is.True(t, size >= 1<<20-2000, "batch that is not the last is well below one MiB")
		}
	})

	t.Run("should write a row larger than a batch in a batch of its own", func(t *testing.T) {
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		large := strings.Repeat("x", 2<<20)
		is.NotError(t, w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{text("a")}))
		is.NotError(t, w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{text(large)}))
		is.NotError(t, w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{text("b")}))
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, 3, len(items))
		is.Equal(t, large, items[1].change.GetUpsertRows().GetRows()[0].GetValues()[0].GetText())
	})

	t.Run("should copy the values it is handed", func(t *testing.T) {
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		columns := []uint32{0}
		v := integer(1)
		is.NotError(t, w.UpsertRow("t", columns, []*s4qlpb.Value{v}))
		v.SetInteger(2)
		columns[0] = 1
		is.NotError(t, w.UpsertRow("t", columns, []*s4qlpb.Value{integer(3)}))
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, 2, len(items))
		is.True(t, proto.Equal(upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)}), items[0].change), "the first change differs")
		is.True(t, proto.Equal(upsertRows("t", []uint32{1}, []*s4qlpb.Value{integer(3)}), items[1].change), "the second change differs")
	})

	t.Run("should write and read back a default of every type, DEFAULT NULL apart from no default, and DEFAULT NULL on a column that does not take NULL and on the primary key", func(t *testing.T) {
		creates := []*s4qlpb.Change{
			withDefault(withDefault(withDefault(withDefault(withDefault(everyType(), 0, integer(math.MinInt64)), 1, integer(math.MaxInt64)), 2, realValue(-math.SmallestNonzeroFloat64)), 3, text("it's \"q\" \n\t é😀")), 4, blob([]byte{0, 0xff, '\'', 'x'})),
			withDefault(withDefault(withDefault(withDefault(createTypedTable("n", []string{"k", "a", "b", "c"}, []s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_INT}, []uint32{0}), 0, null()), 1, null()), 2, blob(nil)), 3, null()),
			withDefault(withDefault(nullable(createTypedTable("m", []string{"k", "a", "b", "c"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_REAL}, []uint32{0, 3}), 1, 2), 1, null()), 2, text("")),
		}
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		for _, c := range creates {
			is.NotError(t, w.CreateTable(c.GetCreateTable()))
		}
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, len(creates), len(items))
		for i, c := range creates {
			is.True(t, proto.Equal(c, items[i].change), "a create table differs", i)
		}
		m := items[2].change.GetCreateTable().GetColumns()
		is.True(t, m[1].HasDefault() && m[1].GetDefault().GetLiteral().HasNull(), "the nullable column with DEFAULT NULL has no default NULL")
		is.True(t, !m[0].HasDefault() && !m[3].HasDefault(), "a column without a default has one")
	})

	t.Run("should write and read back a default of every kind of node, every operator, and every function, with the operands in their order, and a tree at each limit", func(t *testing.T) {
		deepest := literal(text("a"))
		for range format.MaxExpressionDepth - 1 {
			deepest = call(lower, deepest)
		}
		creates := []*s4qlpb.Change{
			everyExpression(),
			// The operands of each operator that is not commutative, and of a concatenation, both ways.
			withExpression(withExpression(createTable("s", []string{"k", "a"}, []uint32{0}), 0, operation(subtract, literal(integer(7)), literal(integer(4)))), 1, operation(subtract, literal(integer(4)), literal(integer(7)))),
			withExpression(withExpression(createTable("d", []string{"k", "a"}, []uint32{0}), 0, operation(divide, literal(integer(7)), literal(integer(4)))), 1, operation(divide, literal(integer(4)), literal(integer(7)))),
			withExpression(withExpression(createTypedTable("c", []string{"k", "a"}, []s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT}, []uint32{0}), 0, operation(concatenate, literal(text("a")), literal(text("b")))), 1, operation(concatenate, literal(text("b")), literal(text("a")))),
			// The limits: 1000 nodes deep, of operations and of calls, and 10,000 nodes.
			withExpression(createTable("deep", []string{"k"}, []uint32{0}), 0, chain(format.MaxExpressionDepth)),
			withExpression(createTypedTable("calls", []string{"k"}, []s4qlpb.Type{s4qlpb.Type_TYPE_TEXT}, []uint32{0}), 0, deepest),
			withExpression(createTable("wide", []string{"k"}, []uint32{0}), 0, operation(negate, wide(9_999))),
			// A real with an integer either way, and a negation of a real, each for a column of type REAL.
			withExpression(withExpression(withExpression(createTypedTable("r", []string{"k", "a", "b"}, []s4qlpb.Type{s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_REAL}, []uint32{0}),
				0, operation(multiply, literal(integer(2)), literal(realValue(0.5)))), 1, operation(multiply, literal(realValue(0.5)), literal(integer(2)))), 2, operation(negate, literal(realValue(math.MaxFloat64)))),
			// hex of text and of a blob, and of an empty one of each.
			withExpression(withExpression(withExpression(createTypedTable("h", []string{"k", "a", "b"}, []s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT}, []uint32{0}),
				0, call(hexOf, literal(text("it's")))), 1, call(hexOf, literal(blob(nil)))), 2, call(hexOf, literal(text("")))),
			// strftime and randomblob, as goqite's table has them, and each at its place in the others.
			goqiteTable(),
		}
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		for i, c := range creates {
			is.NotError(t, w.CreateTable(c.GetCreateTable()), fmt.Sprint(i))
		}
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, len(creates), len(items))
		for i, c := range creates {
			is.True(t, proto.Equal(c, items[i].change), "a create table differs", i)
		}
		// The order of the operands is not left to proto.Equal alone.
		operands := items[1].change.GetCreateTable().GetColumns()[0].GetDefault().GetOperation().GetOperands()
		is.Equal(t, 2, len(operands))
		is.Equal(t, int64(7), operands[0].GetLiteral().GetInteger())
		is.Equal(t, int64(4), operands[1].GetLiteral().GetInteger())
		id := items[0].change.GetCreateTable().GetColumns()[0].GetDefault()
		is.Equal(t, s4qlpb.Operator_OPERATOR_CONCATENATE, id.GetOperation().GetOperator())
		is.Equal(t, "m_", id.GetOperation().GetOperands()[0].GetLiteral().GetText())
		is.Equal(t, s4qlpb.Function_FUNCTION_LOWER, id.GetOperation().GetOperands()[1].GetCall().GetFunction())
		is.Equal(t, s4qlpb.Function_FUNCTION_HEX, id.GetOperation().GetOperands()[1].GetCall().GetArguments()[0].GetCall().GetFunction())
		is.True(t, math.Signbit(items[0].change.GetCreateTable().GetColumns()[2].GetDefault().GetOperation().GetOperands()[0].GetOperation().GetOperands()[0].GetLiteral().GetReal()), "the operand -0.0 lost its sign")
	})

	t.Run("should write and read back the sign of -0.0 in a row, a primary key, and a default of a table and of an added column", func(t *testing.T) {
		negative := func() *s4qlpb.Value { return realValue(math.Copysign(0, -1)) }
		var b bytes.Buffer
		w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		is.NotError(t, w.CreateTable(withDefault(everyType(), 2, negative()).GetCreateTable()))
		is.NotError(t, w.AddColumn(addColumn("t", "b", s4qlpb.Type_TYPE_REAL, literal(negative())).GetAddColumn()))
		is.NotError(t, w.DeleteRow("t", []*s4qlpb.Value{negative()}))
		is.NotError(t, w.UpsertRow("t", []uint32{0, 1}, []*s4qlpb.Value{negative(), realValue(0)}))
		name, err := w.Close()
		is.NotError(t, err)

		_, items, err := readAll(b.Bytes(), name)
		is.NotError(t, err)
		is.Equal(t, 4, len(items))
		row := items[3].change.GetUpsertRows().GetRows()[0].GetValues()
		for i, v := range []*s4qlpb.Value{
			items[0].change.GetCreateTable().GetColumns()[2].GetDefault().GetLiteral(), items[1].change.GetAddColumn().GetColumn().GetDefault().GetLiteral(),
			items[2].change.GetDeleteRows().GetPrimaryKeys()[0].GetValues()[0], row[0],
		} {
			is.True(t, v.HasReal() && v.GetReal() == 0 && math.Signbit(v.GetReal()), fmt.Sprint(i, ": ", v))
		}
		is.True(t, row[1].HasReal() && !math.Signbit(row[1].GetReal()), "0.0 got a sign")
	})

	t.Run("should make one call of Write for the header and for each change and annotation", func(t *testing.T) {
		var cw countingWriter
		writeExample(t, &cw)
		is.Equal(t, 15, cw.writes)
	})

	t.Run("should refuse a change after an annotation", func(t *testing.T) {
		w, err := format.NewCommitWriter(&bytes.Buffer{}, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		is.NotError(t, w.Annotate(statement("select 1")))
		is.True(t, w.DropTable("t") != nil, "no error")
		_, err = w.Close()
		is.True(t, err != nil, "no error from Close")
	})

	t.Run("should return the error of the underlying writer, and the same error after it", func(t *testing.T) {
		failure := errors.New("disk full")
		fw := &failingWriter{failAfter: 1, err: failure}
		w, err := format.NewCommitWriter(fw, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		is.NotError(t, w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{integer(1)}))
		err = w.DropTable("t")
		is.True(t, errors.Is(err, failure), "error is not the writer's")
		err = w.DropTable("u")
		is.True(t, errors.Is(err, failure), "error is not the writer's the second time")
		_, err = w.Close()
		is.True(t, errors.Is(err, failure), "error is not the writer's from Close")
	})

	t.Run("should return the error of the underlying writer for the header", func(t *testing.T) {
		failure := errors.New("disk full")
		_, err := format.NewCommitWriter(&failingWriter{err: failure}, format.EmptyLog, testCommitTime, testRandom)
		is.True(t, errors.Is(err, failure), "error is not the writer's")
	})

	t.Run("should return an error from Close after Close", func(t *testing.T) {
		w, err := format.NewCommitWriter(&bytes.Buffer{}, format.EmptyLog, testCommitTime, testRandom)
		is.NotError(t, err)
		_, err = w.Close()
		is.NotError(t, err)
		_, err = w.Close()
		is.True(t, err != nil, "no error")
		is.True(t, w.DropTable("t") != nil, "no error from a change")
	})

	t.Run("should refuse a commit time that a header cannot hold", func(t *testing.T) {
		_, err := format.NewCommitWriter(&bytes.Buffer{}, format.EmptyLog, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), testRandom)
		is.True(t, errors.Is(err, format.ErrMalformed), "error is not malformed: "+errorString(err))
	})

	refused := []struct {
		name  string
		write func(w *format.CommitWriter) error
		cause error
		// why it is refused, as the error says it.
		why string
	}{
		{name: "should refuse a create table without a name", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("", []string{"a"}, []uint32{0}).GetCreateTable())
		}, cause: format.ErrMalformed, why: "create_table.table is empty"},
		{name: "should refuse a create table without columns", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("t", nil, []uint32{0}).GetCreateTable())
		}, cause: format.ErrMalformed, why: "has no columns"},
		{name: "should refuse a create table with two columns of the same name", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("t", []string{"a", "A"}, []uint32{0}).GetCreateTable())
		}, cause: format.ErrMalformed, why: "columns[1] has the name \"A\", as column 0 does"},
		{name: "should refuse a create table with an empty primary key", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("t", []string{"a"}, nil).GetCreateTable())
		}, cause: format.ErrMalformed, why: "has no primary key"},
		{name: "should refuse a create table whose primary key points outside its columns", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("t", []string{"a"}, []uint32{2}).GetCreateTable())
		}, cause: format.ErrMalformed, why: "primary_key[0] is column 2 of 1"},
		{name: "should refuse a create table whose primary key lists a column twice", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("t", []string{"a", "b"}, []uint32{0, 0}).GetCreateTable())
		}, cause: format.ErrMalformed, why: "primary_key[1] lists column 0 twice"},
		{name: "should refuse a column of TYPE_UNSPECIFIED", write: func(w *format.CommitWriter) error {
			ct := createTable("t", []string{"a"}, []uint32{0}).GetCreateTable()
			ct.GetColumns()[0].SetType(s4qlpb.Type_TYPE_UNSPECIFIED)
			return w.CreateTable(ct)
		}, cause: format.ErrMalformed, why: "columns[0] has no type"},
		{name: "should refuse a column of a type it does not know", write: func(w *format.CommitWriter) error {
			ct := createTable("t", []string{"a"}, []uint32{0}).GetCreateTable()
			ct.GetColumns()[0].SetType(s4qlpb.Type(6))
			return w.CreateTable(ct)
		}, cause: format.ErrNewerVersion, why: "columns[0].type is 6, which this version of s4ql does not know"},
		{name: "should refuse a primary-key column that takes NULL", write: func(w *format.CommitWriter) error {
			ct := createTable("t", []string{"a", "b"}, []uint32{1}).GetCreateTable()
			ct.GetColumns()[1].SetNullable(true)
			return w.CreateTable(ct)
		}, cause: format.ErrMalformed, why: "primary_key[0] is column 1, which takes NULL"},
		{name: "should refuse a default that is a tree of another type than its column", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withExpression(everyType(), 2, chain(2)).GetCreateTable())
		}, cause: format.ErrMalformed, why: "columns[2].default is an expression of type integer, which a column of type TYPE_REAL does not hold"},
		{name: "should refuse a default with an operator it does not know", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withExpression(everyType(), 0, operation(unknownOperator, literal(integer(1)), literal(integer(2)))).GetCreateTable())
		}, cause: format.ErrNewerVersion, why: "columns[0].default.operation.operator is 20, which this version of s4ql does not know"},
		{name: "should refuse a default with a function it does not know", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withExpression(everyType(), 3, call(unknownFunction, literal(text("a")))).GetCreateTable())
		}, cause: format.ErrNewerVersion, why: "columns[3].default.call.function is 36, which this version of s4ql does not know"},
		{name: "should refuse a default with an operand of a type that its operator does not take", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withExpression(everyType(), 0, operation(add, literal(integer(1)), literal(text("1")))).GetCreateTable())
		}, cause: format.ErrMalformed, why: "columns[0].default.operation.operands[1] is of type text, which OPERATOR_ADD does not take"},
		{name: "should refuse a default that is deeper than 1000 nodes", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withExpression(everyType(), 0, chain(format.MaxExpressionDepth+1)).GetCreateTable())
		}, cause: format.ErrMalformed, why: "is deeper than 1000 nodes"},
		{name: "should refuse a default of more than 10,000 nodes", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withExpression(everyType(), 0, wide(10_001)).GetCreateTable())
		}, cause: format.ErrMalformed, why: "is node 10001 of its tree, above the limit of 10000"},
		{name: "should refuse a default of another type than its column", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withDefault(everyType(), 1, realValue(1)).GetCreateTable())
		}, cause: format.ErrMalformed, why: "columns[1].default.literal is a value of kind real, which a column of type TYPE_INTEGER does not hold"},
		{name: "should refuse a default that is text with the character NUL", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withDefault(everyType(), 3, text("\x00")).GetCreateTable())
		}, cause: format.ErrMalformed, why: "columns[3].default.literal is text that holds the character NUL"},
		{name: "should refuse a default that is infinite", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withDefault(everyType(), 2, realValue(math.Inf(-1))).GetCreateTable())
		}, cause: format.ErrMalformed, why: "columns[2].default.literal is a real that is infinite"},
		{name: "should refuse a delete with a NULL in its key", write: func(w *format.CommitWriter) error {
			return w.DeleteRow("t", []*s4qlpb.Value{integer(1), null()})
		}, cause: format.ErrMalformed, why: "values[1] is NULL, which no primary-key column takes"},
		{name: "should refuse a create table with a field it does not know", write: func(w *format.CommitWriter) error {
			return w.CreateTable(withUnknown(createTable("t", []string{"a"}, []uint32{0}).GetCreateTable(), 9, protowire.VarintType))
		}, cause: format.ErrNewerVersion, why: "create_table holds field 9, which this version of s4ql does not know"},
		{name: "should refuse a create table whose name is not valid UTF-8", write: func(w *format.CommitWriter) error {
			return w.CreateTable(createTable("\xff", []string{"a"}, []uint32{0}).GetCreateTable())
		}, cause: format.ErrMalformed, why: "create_table.table is not valid UTF-8"},
		{name: "should refuse a drop table without a name", write: func(w *format.CommitWriter) error {
			return w.DropTable("")
		}, cause: format.ErrMalformed, why: "drop_table.table is empty"},
		{name: "should refuse a drop table whose name holds NUL", write: func(w *format.CommitWriter) error {
			return w.DropTable("a\x00")
		}, cause: format.ErrMalformed, why: `drop_table.table "a\x00" holds the character NUL`},
		{name: "should refuse a create index without a name", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("", "t", ascending(0)).GetCreateIndex())
		}, cause: format.ErrMalformed, why: "create_index.index is empty"},
		{name: "should refuse a create index without a table name", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("i", "", ascending(0)).GetCreateIndex())
		}, cause: format.ErrMalformed, why: "create_index.table is empty"},
		{name: "should refuse a create index with the name of its table", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("T", "t", ascending(0)).GetCreateIndex())
		}, cause: format.ErrMalformed, why: "is the name of its table"},
		{name: "should refuse a create index without columns", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("i", "t").GetCreateIndex())
		}, cause: format.ErrMalformed, why: "has no columns"},
		{name: "should refuse a create index with a column without a position", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("i", "t", &s4qlpb.IndexColumn{}).GetCreateIndex())
		}, cause: format.ErrMalformed, why: "columns[0] has no column"},
		{name: "should refuse a create index that lists a column twice", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("i", "t", ascending(3), descending(3)).GetCreateIndex())
		}, cause: format.ErrMalformed, why: "columns[1] lists column 3 twice"},
		{name: "should refuse a create index with a field it does not know", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(withUnknown(createIndex("i", "t", ascending(0)).GetCreateIndex(), 9, protowire.VarintType))
		}, cause: format.ErrNewerVersion, why: "create_index holds field 9, which this version of s4ql does not know"},
		{name: "should refuse a create index whose name is not valid UTF-8", write: func(w *format.CommitWriter) error {
			return w.CreateIndex(createIndex("\xff", "t", ascending(0)).GetCreateIndex())
		}, cause: format.ErrMalformed, why: "create_index.index is not valid UTF-8"},
		{name: "should refuse an add column without a table name", write: func(w *format.CommitWriter) error {
			return w.AddColumn(addColumn("", "b", s4qlpb.Type_TYPE_INT, nil).GetAddColumn())
		}, cause: format.ErrMalformed, why: "add_column.table is empty"},
		{name: "should refuse an add column without a column", write: func(w *format.CommitWriter) error {
			return w.AddColumn(s4qlpb.AddColumn_builder{Table: new("t")}.Build())
		}, cause: format.ErrMalformed, why: "add_column has no column"},
		{name: "should refuse an add column with a field it does not know", write: func(w *format.CommitWriter) error {
			return w.AddColumn(withUnknown(addColumn("t", "b", s4qlpb.Type_TYPE_INT, nil).GetAddColumn(), 9, protowire.VarintType))
		}, cause: format.ErrNewerVersion, why: "add_column holds field 9, which this version of s4ql does not know"},
		{name: "should refuse a drop column without a table name", write: func(w *format.CommitWriter) error {
			return w.DropColumn("", 1)
		}, cause: format.ErrMalformed, why: "drop_column.table is empty"},
		{name: "should refuse a drop column after a deleted row", write: func(w *format.CommitWriter) error {
			_ = w.DeleteRow("u", []*s4qlpb.Value{integer(1)})
			return w.DropColumn("t", 1)
		}, cause: format.ErrMalformed, why: "change drop_column comes after a change of rows"},
		{name: "should refuse a drop column after an upserted row", write: func(w *format.CommitWriter) error {
			_ = w.UpsertRow("u", []uint32{0}, []*s4qlpb.Value{integer(1)})
			return w.DropColumn("t", 1)
		}, cause: format.ErrMalformed, why: "change drop_column comes after a change of rows"},
		{name: "should refuse a rename column without a position", write: func(w *format.CommitWriter) error {
			return w.RenameColumn(s4qlpb.RenameColumn_builder{Table: new("t"), Name: new("b")}.Build())
		}, cause: format.ErrMalformed, why: "rename_column has no column"},
		{name: "should refuse a rename table without a new name", write: func(w *format.CommitWriter) error {
			return w.RenameTable(renameTable("t", "").GetRenameTable())
		}, cause: format.ErrMalformed, why: "rename_table.name is empty"},
		{name: "should refuse a rename column after an upserted row", write: func(w *format.CommitWriter) error {
			if err := w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{integer(1)}); err != nil {
				return err
			}
			return w.RenameColumn(renameColumn("t", 0, "b").GetRenameColumn())
		}, cause: format.ErrMalformed, why: "change renames after a change of a row"},
		{name: "should refuse a rename table after a deleted row", write: func(w *format.CommitWriter) error {
			if err := w.DeleteRow("t", []*s4qlpb.Value{integer(1)}); err != nil {
				return err
			}
			return w.RenameTable(renameTable("t", "u").GetRenameTable())
		}, cause: format.ErrMalformed, why: "change renames after a change of a row"},
		{name: "should refuse a drop index without a name", write: func(w *format.CommitWriter) error {
			return w.DropIndex("")
		}, cause: format.ErrMalformed, why: "drop_index.index is empty"},
		{name: "should refuse a drop index whose name holds NUL", write: func(w *format.CommitWriter) error {
			return w.DropIndex("a\x00")
		}, cause: format.ErrMalformed, why: "holds the character NUL"},
		{name: "should refuse an upsert without a table name", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("", []uint32{0}, []*s4qlpb.Value{integer(1)})
		}, cause: format.ErrMalformed, why: "upsert row table is empty"},
		{name: "should refuse an upsert whose table name is not valid UTF-8", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("\xff", []uint32{0}, []*s4qlpb.Value{integer(1)})
		}, cause: format.ErrMalformed, why: "upsert row table is not valid UTF-8"},
		{name: "should refuse an upsert without columns", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", nil, nil)
		}, cause: format.ErrMalformed, why: "upsert row.columns is empty"},
		{name: "should refuse an upsert that lists a column twice", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0, 0}, []*s4qlpb.Value{integer(1), integer(1)})
		}, cause: format.ErrMalformed, why: "columns[1] lists column 0 twice"},
		{name: "should refuse an upsert with fewer values than columns", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1)})
		}, cause: format.ErrMalformed, why: "has 1 values for 2 columns"},
		{name: "should refuse an upsert with a value without a kind", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{{}})
		}, cause: format.ErrMalformed, why: "values[0] has no kind"},
		{name: "should refuse an upsert with a real that is NaN", cause: format.ErrMalformed, why: "is a real that is NaN", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{realValue(math.NaN())})
		}},
		{name: "should refuse an upsert with text that is not valid UTF-8", cause: format.ErrMalformed, why: "is text that is not valid UTF-8", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{text("\xff")})
		}},
		{name: "should refuse an upsert with a real that is infinite", cause: format.ErrMalformed, why: "is a real that is infinite", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{realValue(math.Inf(1))})
		}},
		{name: "should refuse an upsert with text that holds the character NUL", cause: format.ErrMalformed, why: "is text that holds the character NUL", write: func(w *format.CommitWriter) error {
			return w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{text("a\x00b")})
		}},
		{name: "should refuse a delete with text that holds the character NUL", cause: format.ErrMalformed, why: "is text that holds the character NUL", write: func(w *format.CommitWriter) error {
			return w.DeleteRow("t", []*s4qlpb.Value{text("\x00")})
		}},
		{name: "should refuse a delete without a table name", write: func(w *format.CommitWriter) error {
			return w.DeleteRow("", []*s4qlpb.Value{integer(1)})
		}, cause: format.ErrMalformed, why: "delete row table is empty"},
		{name: "should refuse a delete without values", write: func(w *format.CommitWriter) error {
			return w.DeleteRow("t", nil)
		}, cause: format.ErrMalformed, why: "delete row has no values"},
		{name: "should refuse a delete with more values than the key before it in the batch", write: func(w *format.CommitWriter) error {
			if err := w.DeleteRow("t", []*s4qlpb.Value{integer(1)}); err != nil {
				return err
			}
			return w.DeleteRow("t", []*s4qlpb.Value{integer(1), integer(2)})
		}, cause: format.ErrMalformed, why: "has 2 values, and the first key of its batch has 1"},
		{name: "should refuse a delete with a value without a kind", write: func(w *format.CommitWriter) error {
			return w.DeleteRow("t", []*s4qlpb.Value{{}})
		}, cause: format.ErrMalformed, why: "values[0] has no kind"},
		{name: "should refuse an annotation without a kind", write: func(w *format.CommitWriter) error {
			return w.Annotate(&s4qlpb.Annotation{})
		}, cause: format.ErrMalformed, why: "annotation has no kind"},
		{name: "should refuse a statement whose SQL is not valid UTF-8", write: func(w *format.CommitWriter) error {
			return w.Annotate(statement("select '\xff'"))
		}, cause: format.ErrMalformed, why: "statement.sql is not valid UTF-8"},
	}
	for _, test := range refused {
		t.Run(test.name, func(t *testing.T) {
			is.True(t, test.cause == format.ErrMalformed || test.cause == format.ErrNewerVersion, "unexpected cause")
			is.True(t, test.why != "", "missing why")

			var b bytes.Buffer
			w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
			is.NotError(t, err)
			written := b.Len()

			err = test.write(w)
			is.Error(t, test.cause, err)
			for _, other := range []error{format.ErrMalformed, format.ErrNewerVersion, format.ErrNameMismatch} {
				is.True(t, other == test.cause || !errors.Is(err, other), "error also wraps "+other.Error()+": "+errorString(err))
			}
			is.True(t, strings.Contains(errorString(err), test.why), "the error does not say "+test.why+": "+errorString(err))

			is.Equal(t, err, w.DropTable("u"))
			_, closeErr := w.Close()
			is.Equal(t, err, closeErr)
			is.Equal(t, written, b.Len())
		})
	}

	t.Run("should refuse a drop column after deleted rows that are a change of their own", func(t *testing.T) {
		w, err := format.NewCommitWriter(io.Discard, format.Name{}, time.Unix(0, 0), format.Random{1})
		is.NotError(t, err)
		is.NotError(t, w.Change(deleteRows("u", []*s4qlpb.Value{integer(1)})))
		is.Error(t, format.ErrMalformed, w.DropColumn("t", 1))
	})
}

// FuzzCommitWriter writes a commit object of changes and annotations that the input chooses, and
// checks that the reader reads back the same, in the same order, and that the bytes are those of one
// commit object message.
func FuzzCommitWriter(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5})
	f.Add([]byte{0, 0, 2, 0, 0, 6, 1, 2, 0, 6, 3, 0, 1, 7, 0, 7, 2, 6, 0, 1})
	f.Add([]byte{2, 0, 0, 1, 2, 0, 0, 2, 3, 1, 0, 3, 1, 1, 4, 0})
	f.Add(bytes.Repeat([]byte{2, 0, 0, 6, 1, 2, 3}, 40))
	// Two columns added, between a row and another.
	f.Add(join(make([]byte, 16), []byte{0, 2, 1}, make([]byte, 9), make([]byte, 9), []byte{0, 8, 0, 0, 0, 0, 0, 0, 0, 0, 7, 0}, []byte{0, 8}, make([]byte, 9), []byte{1, 0}, []byte{0, 2, 1}, make([]byte, 18)))
	// Two columns dropped before a row, and one after it.
	f.Add(join(make([]byte, 16), []byte{0, 9, 1, 1, 9, 0}, []byte{0, 7}, []byte{0, 9, 2}, []byte{0, 2, 0}, make([]byte, 9), []byte{0, 9, 1}))
	// A create table of three columns, each with a default that is a tree: a sum of a negation of
	// an integer, a quotient of a real and a real, and a concatenation of the hex of a blob and the
	// lower of the hex of text.
	f.Add(join(
		make([]byte, 16),
		[]byte{0, 0, 2, 0, 7},
		[]byte{0, 0, 0, 0, 0, 0, 0, 0, 5}, []byte{4, 0, 0, 0, 0, 0, 0, 0, 3}, []byte{2, 0, 0, 0, 0, 0, 0, 0, 0}, make([]byte, 9), make([]byte, 9),
		[]byte{1, 0x3f, 0xf8, 0, 0, 0, 0, 0, 0}, []byte{0x87, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 20}, make([]byte, 9), make([]byte, 9),
		[]byte{2, 2, 'A', 'b'}, []byte{4, 2, 3, 0},
	))

	f.Fuzz(func(t *testing.T, input []byte) {
		in := &fuzzInput{b: input}
		var b bytes.Buffer
		parent := format.Name(sha256.Sum256(input))
		commitTime := time.Unix(int64(in.uint64()%253402300799), int64(in.uint64()%1_000_000_000))
		sum := sha256.Sum256(parent[:])
		random := format.Random(sum[:16])
		w, err := format.NewCommitWriter(&b, parent, commitTime, random)
		if err != nil {
			t.Fatal(err)
		}

		// want is every change and annotation as the caller handed it: a row or key is an
		// UpsertRows or DeleteRows of one.
		var want []item
		annotating, rows := false, false
		for i := 0; in.more() && i < 200; i++ {
			table := []string{"a", "b", "c"}[in.byte()%3]
			var err error
			var c *s4qlpb.Change
			switch op := in.byte() % 10; op {
			case 0:
				c = createTable(table, []string{"x", "y", "z"}[:1+in.byte()%3], []uint32{0})
				// The columns outside the primary key take NULL by the bits of a byte, and each column
				// has a default by the bits of another, of the type of the column, which is that of the
				// default, or NULL on a column of type INT.
				nullable, defaults := in.byte(), in.byte()
				for i, column := range c.GetCreateTable().GetColumns() {
					if i > 0 && nullable&(1<<(i-1)) != 0 {
						column.SetNullable(true)
					}
					if defaults&(1<<i) == 0 {
						continue
					}
					// The default is a tree of the type of the value, with the value as a leaf, or the
					// value alone, as the next bytes say.
					v := in.value()
					column.SetDefault(in.expression(v, 4))
					switch v.WhichKind() {
					case s4qlpb.Value_Integer_case:
						column.SetType([]s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER}[defaults>>7])
					case s4qlpb.Value_Real_case:
						column.SetType(s4qlpb.Type_TYPE_REAL)
					case s4qlpb.Value_Text_case:
						column.SetType(s4qlpb.Type_TYPE_TEXT)
					case s4qlpb.Value_Blob_case:
						column.SetType(s4qlpb.Type_TYPE_BLOB)
					}
				}
				// The highest bit gives the table a constraint of uniqueness on its second column, before
				// the primary key by the bit below, or where that is one INTEGER column.
				if columns := c.GetCreateTable().GetColumns(); nullable&0x80 != 0 && len(columns) > 1 {
					before := 0
					if nullable&0x40 != 0 || columns[0].GetType() == s4qlpb.Type_TYPE_INTEGER {
						before = 1
					}
					unique(c, before, []uint32{1})
				}
				// The bit below those gives it a foreign key on its first column, which the bit below that
				// makes a constraint of the table, and on its last too.
				if columns := c.GetCreateTable().GetColumns(); nullable&0x20 != 0 {
					keys := []*s4qlpb.ForeignKey{foreignKey("b", cascade, []uint32{0}, "x")}
					if nullable&0x10 != 0 {
						tableConstraint(keys[0])
					}
					if nullable&0x40 != 0 {
						onUpdate(keys[0], updateCascade)
					}
					if last := columns[len(columns)-1]; last.GetNullable() {
						keys = append(keys, foreignKey(table, setNull, []uint32{uint32(len(columns) - 1)}, "y"))
					}
					foreignKeys(c, keys...)
				}
				err = w.CreateTable(c.GetCreateTable())
			case 1:
				c = dropTable(table)
				err = w.DropTable(table)
			case 2, 3:
				columns := [][]uint32{{0}, {0, 1}, {2, 0, 1}}[in.byte()%3]
				values := make([]*s4qlpb.Value, len(columns))
				for i := range values {
					values[i] = in.value()
				}
				c = upsertRows(table, columns, values)
				err = w.UpsertRow(table, columns, values)
			case 4:
				// Every key of a table has the same number of values.
				key := make([]*s4qlpb.Value, 1+len(table)%2+int(table[0]-'a'))
				for i := range key {
					key[i] = in.keyValue()
				}
				c = deleteRows(table, key)
				err = w.DeleteRow(table, key)
			case 6:
				// An index with a name of its own, on up to three distinct columns, each in the
				// direction of a bit.
				positions := [][]uint32{{0}, {1, 0}, {2, 0, 1}, {4_000_000_000}}[in.byte()%4]
				directions := in.byte()
				columns := make([]*s4qlpb.IndexColumn, len(positions))
				for i, position := range positions {
					columns[i] = ascending(position)
					if directions&(1<<i) != 0 {
						columns[i] = descending(position)
					}
				}
				c = createIndex(table+"_i", table, columns...)
				if directions&0x80 != 0 {
					uniqueIndex(c)
				}
				err = w.CreateIndex(c.GetCreateIndex())
			case 7:
				c = dropIndex(table + "_i")
				err = w.DropIndex(table + "_i")
			case 8:
				// A column with a default, a value or a tree with it as a leaf, or without one, as a byte
				// says.
				v, typ := in.value(), s4qlpb.Type_TYPE_INT
				switch v.WhichKind() {
				case s4qlpb.Value_Real_case:
					typ = s4qlpb.Type_TYPE_REAL
				case s4qlpb.Value_Text_case:
					typ = s4qlpb.Type_TYPE_TEXT
				case s4qlpb.Value_Blob_case:
					typ = s4qlpb.Type_TYPE_BLOB
				}
				var dflt *s4qlpb.Expression
				how := in.byte()
				if how%4 != 0 {
					dflt = in.expression(v, 4)
				}
				c = addColumn(table, "added", typ, dflt)
				if how&0x80 != 0 {
					c.GetAddColumn().SetForeignKeys([]*s4qlpb.ForeignKey{foreignKey("c", setNull, nil, "x")})
				}
				err = w.AddColumn(c.GetAddColumn())
			case 9:
				position := []uint32{0, 1, 2, 4_000_000_000}[in.byte()%4]
				c = dropColumn(table, position)
				err = w.DropColumn(table, position)
				if rows && !annotating {
					if !errors.Is(err, format.ErrMalformed) {
						t.Fatalf("a drop of a column after a row gives %v", err)
					}
					return
				}
			case 5:
				a := statement(strings.ToValidUTF8(in.string(), "?"))
				if err := w.Annotate(a); err != nil {
					t.Fatal(err)
				}
				annotating = true
				want = append(want, item{annotation: a})
				continue
			}

			if annotating {
				if err == nil {
					t.Fatal("a change after an annotation is not refused")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			rows = rows || c.HasUpsertRows() || c.HasDeleteRows()
			want = append(want, item{change: c})
		}
		name, err := w.Close()
		if err != nil {
			t.Fatal(err)
		}

		h, items, err := readAll(b.Bytes(), name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(random[:], h.GetRandom()) {
			t.Fatalf("read the random value %x, and wrote %x", h.GetRandom(), random)
		}
		var got []item
		for _, item := range items {
			got = append(got, unbatch(t, item)...)
		}
		if len(got) != len(want) {
			t.Fatalf("read %v changes and annotations, and wrote %v", len(got), len(want))
		}
		for i := range want {
			if !proto.Equal(want[i].change, got[i].change) || !proto.Equal(want[i].annotation, got[i].annotation) {
				t.Fatalf("item %v differs:\n%v %v\n%v %v", i, want[i].change, want[i].annotation, got[i].change, got[i].annotation)
			}
		}

		var whole s4qlpb.CommitObject
		if err := proto.Unmarshal(b.Bytes(), &whole); err != nil {
			t.Fatal(err)
		}
		again, err := proto.MarshalOptions{Deterministic: true}.Marshal(&whole)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b.Bytes(), again) {
			t.Fatal("the whole message marshals to other bytes")
		}
	})
}

// unbatch an UpsertRows or DeleteRows into one change for each row or key, and check that the batch
// is no larger than about one MiB, unless it holds one row or key.
func unbatch(t *testing.T, it item) []item {
	t.Helper()
	switch {
	case it.change.GetUpsertRows() != nil:
		ur := it.change.GetUpsertRows()
		if len(ur.GetRows()) > 1 && proto.Size(ur) > 1<<20+100 {
			t.Fatalf("batch of %v rows is %v bytes", len(ur.GetRows()), proto.Size(ur))
		}
		var items []item
		for _, row := range ur.GetRows() {
			items = append(items, item{change: upsertRows(ur.GetTable(), ur.GetColumns(), row.GetValues())})
		}
		return items
	case it.change.GetDeleteRows() != nil:
		dr := it.change.GetDeleteRows()
		if len(dr.GetPrimaryKeys()) > 1 && proto.Size(dr) > 1<<20+100 {
			t.Fatalf("batch of %v keys is %v bytes", len(dr.GetPrimaryKeys()), proto.Size(dr))
		}
		var items []item
		for _, key := range dr.GetPrimaryKeys() {
			items = append(items, item{change: deleteRows(dr.GetTable(), key.GetValues())})
		}
		return items
	default:
		return []item{it}
	}
}

// fuzzInput hands out the bytes of a fuzz input as choices, and zeros when it runs out.
type fuzzInput struct {
	b []byte
}

func (in *fuzzInput) more() bool {
	return len(in.b) > 0
}

func (in *fuzzInput) byte() byte {
	if len(in.b) == 0 {
		return 0
	}
	c := in.b[0]
	in.b = in.b[1:]
	return c
}

func (in *fuzzInput) uint64() uint64 {
	var v uint64
	for range 8 {
		v = v<<8 | uint64(in.byte())
	}
	return v
}

// string of up to 15 bytes, or a large one of 300 KiB, so that batches fill up.
func (in *fuzzInput) string() string {
	n := int(in.byte())
	if n == 255 {
		return strings.Repeat("x", 300<<10)
	}
	n %= 16
	n = min(n, len(in.b))
	s := string(in.b[:n])
	in.b = in.b[n:]
	return s
}

// value of any kind, with what the writer refuses in a change made valid: a real that is NaN or
// infinite made null, and text made valid UTF-8 without the character NUL.
func (in *fuzzInput) value() *s4qlpb.Value {
	switch in.byte() % 5 {
	case 0:
		return integer(int64(in.uint64()))
	case 1:
		f := math.Float64frombits(in.uint64())
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return null()
		}
		return realValue(f)
	case 2:
		return text(strings.ReplaceAll(strings.ToValidUTF8(in.string(), "?"), "\x00", "?"))
	case 3:
		return blob([]byte(in.string()))
	default:
		return null()
	}
}

// expression of the type of the value v, as the next bytes say: v alone, or, for an integer, a
// real, or text, a valid tree at most depth operators and calls deep with v as its first leaf,
// which has the type of v; or, for a blob, a call of randomblob of a tree of integers. NULL is
// always alone.
func (in *fuzzInput) expression(v *s4qlpb.Value, depth int) *s4qlpb.Expression {
	if depth == 0 || !in.more() {
		return literal(v)
	}
	choice := in.byte()
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case, s4qlpb.Value_Real_case:
		other := integer(int64(in.uint64()))
		if v.WhichKind() == s4qlpb.Value_Real_case && choice&0x80 != 0 {
			other = realValue(float64(int64(in.uint64())) / 8)
		}
		switch choice % 8 {
		case 0, 1:
			return literal(v)
		case 2:
			return operation(negate, in.expression(v, depth-1))
		case 3:
			// The value on the right.
			return operation(subtract, in.expression(other, depth-1), in.expression(v, depth-1))
		default:
			return operation([]s4qlpb.Operator{add, subtract, multiply, divide}[choice%4], in.expression(v, depth-1), in.expression(other, depth-1))
		}
	case s4qlpb.Value_Text_case:
		switch choice % 8 {
		case 0, 1:
			return literal(v)
		case 2:
			return call(lower, in.expression(v, depth-1))
		case 3:
			return call(hexOf, in.expression(v, depth-1))
		case 4:
			return operation(concatenate, call(hexOf, literal(blob([]byte(v.GetText())))), in.expression(v, depth-1))
		case 5:
			return call(strftime, in.expression(v, depth-1))
		default:
			return operation(concatenate, in.expression(v, depth-1), in.expression(text(strings.ReplaceAll(strings.ToValidUTF8(in.string(), "?"), "\x00", "?")), depth-1))
		}
	case s4qlpb.Value_Blob_case:
		if choice%4 == 0 {
			return call(randomblob, in.expression(integer(int64(in.uint64())), depth-1))
		}
	}
	return literal(v)
}

// keyValue of any kind but NULL, which the writer refuses in a primary key, as [fuzzInput.value]
// makes it: a NULL is made the integer 0.
func (in *fuzzInput) keyValue() *s4qlpb.Value {
	v := in.value()
	if v.WhichKind() == s4qlpb.Value_Null_case {
		return integer(0)
	}
	return v
}

// writeExample commit object to w, with every kind of change and two annotations, and return its
// name.
func writeExample(t *testing.T, w interface{ Write([]byte) (int, error) }) format.Name {
	t.Helper()
	cw, err := format.NewCommitWriter(w, format.Name(sha256.Sum256([]byte("parent"))), testCommitTime, testRandom)
	is.NotError(t, err)
	is.NotError(t, cw.RenameTable(renameTable("t", "u").GetRenameTable()))
	is.NotError(t, cw.RenameColumn(renameColumn("u", 1, "v").GetRenameColumn()))
	is.NotError(t, cw.CreateTable(exampleCreateTable()))
	is.NotError(t, cw.DropColumn("u", 2))
	is.NotError(t, cw.UpsertRow("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1), text("a")}))
	is.NotError(t, cw.UpsertRow("t", []uint32{0, 1}, []*s4qlpb.Value{integer(2), null()}))
	is.NotError(t, cw.UpsertRow("t", []uint32{1, 0}, []*s4qlpb.Value{blob([]byte{1}), integer(3)}))
	is.NotError(t, cw.DeleteRow("t", []*s4qlpb.Value{integer(1)}))
	is.NotError(t, cw.DeleteRow("t", []*s4qlpb.Value{integer(2)}))
	is.NotError(t, cw.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{integer(4)}))
	is.NotError(t, cw.DropTable("t"))
	is.NotError(t, cw.CreateIndex(createIndex("u_v", "u", descending(1), ascending(0)).GetCreateIndex()))
	is.NotError(t, cw.DropIndex("u_w"))
	is.NotError(t, cw.AddColumn(addColumn("u", "w", s4qlpb.Type_TYPE_INT, literal(integer(1))).GetAddColumn()))
	is.NotError(t, cw.Annotate(statement("insert into t values (?, ?)")))
	is.NotError(t, cw.Annotate(statement("drop table t")))
	name, err := cw.Close()
	is.NotError(t, err)
	return name
}

func exampleCreateTable() *s4qlpb.CreateTable {
	return createTable("t", []string{"id", "v"}, []uint32{0}).GetCreateTable()
}

// countingWriter counts the calls of Write.
type countingWriter struct {
	writes int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.writes++
	return len(p), nil
}

// failingWriter fails with err after failAfter calls of Write.
type failingWriter struct {
	failAfter int
	err       error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.failAfter == 0 {
		return 0, w.err
	}
	w.failAfter--
	return len(p), nil
}

func TestAppendRow(t *testing.T) {
	t.Run("should write the same commit object from marshalled rows and keys as from their values", func(t *testing.T) {
		rows := [][]*s4qlpb.Value{
			{integer(1), text("a")}, {integer(math.MinInt64), null()}, {realValue(math.Copysign(0, -1)), blob([]byte{})}, {text(""), blob([]byte{0, 1})},
			{text(strings.Repeat("a", 1<<20)), integer(2)}, {integer(3), integer(4)},
		}
		write := func(marshalled bool) []byte {
			var b bytes.Buffer
			w, err := format.NewCommitWriter(&b, format.EmptyLog, testCommitTime, testRandom)
			is.NotError(t, err)
			columns := []uint32{0, 1}
			for _, table := range []string{"t", "u"} {
				for _, row := range rows {
					if key := row[:1]; marshalled {
						bs, err := format.AppendPrimaryKey([]byte("before"), key)
						is.NotError(t, err)
						is.NotError(t, w.DeleteMarshalledRow(table, 1, bs[len("before"):]))
					} else {
						is.NotError(t, w.DeleteRow(table, key))
					}
				}
				for _, row := range rows {
					if marshalled {
						bs, err := format.AppendRow([]byte("before"), row)
						is.NotError(t, err)
						is.NotError(t, w.UpsertMarshalledRow(table, columns, len(row), bs[len("before"):]))
					} else {
						is.NotError(t, w.UpsertRow(table, columns, row))
					}
				}
			}
			_, err = w.Close()
			is.NotError(t, err)
			return b.Bytes()
		}
		is.True(t, bytes.Equal(write(false), write(true)), "the bytes differ")
	})

	t.Run("should refuse the values that the writer refuses", func(t *testing.T) {
		for _, v := range []*s4qlpb.Value{{}, text("\xff"), text("\x00"), realValue(math.NaN()), realValue(math.Inf(-1))} {
			_, err := format.AppendRow(nil, []*s4qlpb.Value{integer(1), v})
			is.Error(t, format.ErrMalformed, err)
			_, err = format.AppendPrimaryKey(nil, []*s4qlpb.Value{integer(1), v})
			is.Error(t, format.ErrMalformed, err)
		}
		for _, key := range [][]*s4qlpb.Value{nil, {null()}} {
			_, err := format.AppendPrimaryKey(nil, key)
			is.Error(t, format.ErrMalformed, err)
		}
	})

	t.Run("should refuse the names of a table, the columns, and the numbers of values that the writer refuses, for marshalled rows and keys too", func(t *testing.T) {
		row, err := format.AppendRow(nil, []*s4qlpb.Value{integer(1)})
		is.NotError(t, err)
		for _, write := range []func(w *format.CommitWriter) error{
			func(w *format.CommitWriter) error { return w.UpsertMarshalledRow("", []uint32{0}, 1, row) },
			func(w *format.CommitWriter) error { return w.UpsertMarshalledRow("t", nil, 0, row) },
			func(w *format.CommitWriter) error { return w.DeleteMarshalledRow("", 1, row) },
			// A row with another number of values than there are columns, and a key with another than the one before.
			func(w *format.CommitWriter) error { return w.UpsertMarshalledRow("t", []uint32{0, 1}, 1, row) },
			func(w *format.CommitWriter) error {
				is.NotError(t, w.DeleteMarshalledRow("t", 1, row))
				return w.DeleteMarshalledRow("t", 2, row)
			},
		} {
			w, err := format.NewCommitWriter(io.Discard, format.EmptyLog, testCommitTime, testRandom)
			is.NotError(t, err)
			is.Error(t, format.ErrMalformed, write(w))
		}
	})
}
