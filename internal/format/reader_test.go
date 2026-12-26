package format_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestCommitReader(t *testing.T) {
	t.Run("should read the header, then the changes and annotations in order, then the end", func(t *testing.T) {
		b := join(
			record(1, testHeader()),
			record(2, createTable("t", []string{"a"}, []uint32{0})),
			record(3, statement("insert into t values (1)")),
			record(2, upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)})),
			record(3, statement("delete from t")),
			record(2, deleteRows("t", []*s4qlpb.Value{integer(1)})),
			record(2, dropTable("t")),
		)

		h, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.True(t, proto.Equal(testHeader(), h), "header differs")
		is.Equal(t, 6, len(items))
		is.Equal(t, s4qlpb.Change_CreateTable_case, items[0].change.WhichKind())
		is.Equal(t, "insert into t values (1)", items[1].annotation.GetStatement().GetSql())
		is.Equal(t, s4qlpb.Change_UpsertRows_case, items[2].change.WhichKind())
		is.Equal(t, "delete from t", items[3].annotation.GetStatement().GetSql())
		is.Equal(t, s4qlpb.Change_DeleteRows_case, items[4].change.WhichKind())
		is.Equal(t, s4qlpb.Change_DropTable_case, items[5].change.WhichKind())
	})

	t.Run("should read a commit object with only a header", func(t *testing.T) {
		b := record(1, testHeader())
		h, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.NotNil(t, h)
		is.Equal(t, 0, len(items))
	})

	t.Run("should return the header from Header before Next, and the same error after the end", func(t *testing.T) {
		b := record(1, testHeader())
		r := format.NewCommitReader(bytes.NewReader(b), nameOf(b))
		h, err := r.Header()
		is.NotError(t, err)
		is.True(t, proto.Equal(testHeader(), h), "header differs")
		h2, err := r.Header()
		is.NotError(t, err)
		is.True(t, h == h2, "header is read twice")

		_, _, err = r.Next()
		is.True(t, errors.Is(err, io.EOF), "not the end")
		_, _, err = r.Next()
		is.True(t, errors.Is(err, io.EOF), "not the end the second time")
	})

	t.Run("should read a record that is larger than the read buffer", func(t *testing.T) {
		large := strings.Repeat("x", 3<<20)
		b := join(record(1, testHeader()), record(2, upsertRows("t", []uint32{0}, []*s4qlpb.Value{text(large)})))
		_, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.Equal(t, large, items[0].change.GetUpsertRows().GetRows()[0].GetValues()[0].GetText())
	})

	t.Run("should read empty text, an empty blob, zero, the extremes of a real and an integer, and text with every byte but NUL as values", func(t *testing.T) {
		var all []byte
		for b := 1; b < 0x80; b++ {
			all = append(all, byte(b))
		}
		values := []*s4qlpb.Value{text(""), blob(nil), integer(0), realValue(0), realValue(math.MaxFloat64), realValue(-math.MaxFloat64),
			realValue(math.SmallestNonzeroFloat64), integer(math.MinInt64), integer(math.MaxInt64), text(string(all) + "ü😀"), blob([]byte{0, 0, 0xff}), null()}
		columns := make([]uint32, len(values))
		for i := range columns {
			columns[i] = uint32(i)
		}
		b := join(record(1, testHeader()), record(2, upsertRows("t", columns, values)))
		_, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		got := items[0].change.GetUpsertRows().GetRows()[0].GetValues()
		for i := range values {
			is.True(t, proto.Equal(values[i], got[i]), values[i].String())
		}
	})

	t.Run("should hand out a statement of the shape before version 0 lost its parameters with its text, and the parameters as a field it does not know", func(t *testing.T) {
		a := oldStatement("select ?, ?, ?", realValue(math.Copysign(0, -1)), realValue(math.NaN()), text("a\x00b"))
		b := join(record(1, testHeader()), record(3, a))
		_, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.Equal(t, 1, len(items))
		is.Equal(t, "select ?, ?, ?", items[0].annotation.GetStatement().GetSql())
		is.True(t, proto.Equal(a, items[0].annotation), "annotation differs")
	})

	for name, field := range map[string][]byte{"bytes that are no value": {0xff}, "a value of text that is not valid UTF-8": {0x1a, 0x01, 0xff}} {
		t.Run("should hand out a statement whose field 2 holds "+name+", since it does not read the field", func(t *testing.T) {
			a := statement("select ?")
			s := a.GetStatement().ProtoReflect()
			s.SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), field))
			b := join(record(1, testHeader()), record(3, a))
			_, items, err := readAll(b, nameOf(b))
			is.NotError(t, err)
			is.Equal(t, 1, len(items))
			is.Equal(t, "select ?", items[0].annotation.GetStatement().GetSql())
			is.True(t, proto.Equal(a, items[0].annotation), "annotation differs")
		})
	}

	t.Run("should report a mismatch with the name at the end, after handing out what it read", func(t *testing.T) {
		b := join(record(1, testHeader()), record(2, dropTable("t")))
		r := format.NewCommitReader(bytes.NewReader(b), format.Name(sha256.Sum256([]byte("other"))))
		_, err := r.Header()
		is.NotError(t, err)
		c, _, err := r.Next()
		is.NotError(t, err)
		is.NotNil(t, c)
		_, _, err = r.Next()
		is.True(t, errors.Is(err, format.ErrNameMismatch), "error is not a mismatch: "+errorString(err))
		_, _, err = r.Next()
		is.True(t, errors.Is(err, format.ErrNameMismatch), "error is not a mismatch the second time: "+errorString(err))
	})

	t.Run("should report a mismatch with the name, not the version, for a newer commit object that does not match its name", func(t *testing.T) {
		b := join(record(1, header(1, format.EmptyLog[:], time.Unix(0, 0))), record(2, dropTable("t")))
		_, _, err := readAll(b, format.Name(sha256.Sum256([]byte("other"))))
		is.True(t, errors.Is(err, format.ErrNameMismatch), "error is not a mismatch: "+errorString(err))
		is.True(t, !errors.Is(err, format.ErrNewerVersion), "error is newer version")
	})

	t.Run("should report a mismatch with the name, not the refusal, for a corrupt commit object", func(t *testing.T) {
		b := join(record(1, testHeader()), record(2, dropTable("t")))
		name := nameOf(b)
		corrupt := bytes.Clone(b)
		corrupt[len(corrupt)-1] = 0xff
		_, _, err := readAll(corrupt, name)
		is.True(t, errors.Is(err, format.ErrNameMismatch), "error is not a mismatch: "+errorString(err))
		is.True(t, !errors.Is(err, format.ErrMalformed), "error is malformed")
	})

	t.Run("should report a mismatch with the name for a commit object that was cut short", func(t *testing.T) {
		b := join(record(1, testHeader()), record(2, dropTable("t")))
		_, _, err := readAll(b[:len(b)-2], nameOf(b))
		is.True(t, errors.Is(err, format.ErrNameMismatch), "error is not a mismatch: "+errorString(err))
	})

	t.Run("should read the rest of the commit object after a refusal before it compares the name", func(t *testing.T) {
		b := join(record(2, dropTable("t")), record(1, testHeader()), bytes.Repeat([]byte{0xff}, 100<<10))
		src := bytes.NewReader(b)
		_, _, err := readAll2(src, nameOf(b))
		is.True(t, errors.Is(err, format.ErrMalformed), "error is not malformed: "+errorString(err))
		is.Equal(t, 0, src.Len())
	})

	t.Run("should return an error of the source as it is, and not as one of the three cases", func(t *testing.T) {
		b := join(record(1, testHeader()), record(2, dropTable("t")))
		failure := errors.New("connection reset")
		src := io.MultiReader(bytes.NewReader(b[:len(b)-2]), &errorReader{err: failure})
		_, _, err := readAll2(src, nameOf(b))
		is.True(t, errors.Is(err, failure), "error is not the source's: "+errorString(err))
		is.True(t, !errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion), "error is one of the three")
	})

	t.Run("should return an error of the source that fails once and then ends", func(t *testing.T) {
		b := join(record(1, testHeader()), record(2, dropTable("t")))
		failure := errors.New("connection reset")
		src := io.MultiReader(bytes.NewReader(b[:len(b)-2]), &errorReader{err: failure, once: true})
		_, _, err := readAll2(src, nameOf(b))
		is.True(t, errors.Is(err, failure), "error is not the source's: "+errorString(err))
		is.True(t, !errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion), "error is one of the three")
	})

	t.Run("should return an error of the source while it reads the rest after a refusal", func(t *testing.T) {
		b := join(record(2, dropTable("t")), record(1, testHeader()))
		failure := errors.New("connection reset")
		src := io.MultiReader(bytes.NewReader(b), &errorReader{err: failure})
		_, _, err := readAll2(src, nameOf(b))
		is.True(t, errors.Is(err, failure), "error is not the source's: "+errorString(err))
		is.True(t, !errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion), "error is one of the three")
	})

	t.Run("should return an error of the source returned with the bytes completing a 64 KiB valid record", func(t *testing.T) {
		hdr := record(1, testHeader())
		prefix, payload := exactChangeRecord(t, dropTable, 64<<10)
		b := join(hdr, prefix, payload)
		failure := errors.New("connection reset")
		src := &chunkReader{chunks: []chunk{
			{b: join(hdr, prefix)},
			{b: payload, err: failure},
		}}

		r := format.NewCommitReader(src, nameOf(b))
		_, err := r.Header()
		is.NotError(t, err)

		_, _, err = r.Next()
		is.True(t, errors.Is(err, failure), "error is not the source's: "+errorString(err))
		is.True(t, !errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion), "error is one of the three")

		_, _, err = r.Next()
		is.True(t, errors.Is(err, failure), "error is not sticky on Next: "+errorString(err))
		_, err = r.Header()
		is.True(t, errors.Is(err, failure), "error is not sticky on Header: "+errorString(err))
	})

	t.Run("should return an error of the source returned with the bytes completing a 64 KiB rejected record", func(t *testing.T) {
		other := format.Name(sha256.Sum256([]byte("other")))
		cases := []struct {
			name  string
			build func(padding string) *s4qlpb.Change
		}{
			{name: "malformed", build: func(padding string) *s4qlpb.Change {
				return upsertRows("t", []uint32{0, 0}, []*s4qlpb.Value{text(padding), integer(1)})
			}},
			{name: "newer version", build: func(padding string) *s4qlpb.Change {
				return withUnknown(dropTable(padding), 8, protowire.VarintType)
			}},
		}

		for _, tc := range cases {
			hdr := record(1, testHeader())
			prefix, payload := exactChangeRecord(t, tc.build, 64<<10)
			b := join(hdr, prefix, payload)
			for nameKind, name := range map[string]format.Name{"matching name": nameOf(b), "wrong name": other} {
				t.Run(tc.name+" with "+nameKind, func(t *testing.T) {
					failure := errors.New("connection reset")
					src := &chunkReader{chunks: []chunk{
						{b: join(hdr, prefix)},
						{b: payload, err: failure},
					}}

					r := format.NewCommitReader(src, name)
					_, err := r.Header()
					is.NotError(t, err)

					_, _, err = r.Next()
					is.True(t, errors.Is(err, failure), "error is not the source's: "+errorString(err))
					is.True(t, !errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion), "error is one of the three")

					_, _, err = r.Next()
					is.True(t, errors.Is(err, failure), "error is not sticky: "+errorString(err))
				})
			}
		}
	})

	t.Run("should return an error of the source returned with a small rejected record when the source fails once and then ends", func(t *testing.T) {
		other := format.Name(sha256.Sum256([]byte("other")))
		cases := map[string][]byte{
			"malformed":     record(2, dropTable("t")),
			"newer version": record(1, header(1, format.EmptyLog[:], time.Unix(0, 0))),
		}

		for kind, b := range cases {
			for nameKind, name := range map[string]format.Name{"matching name": nameOf(b), "wrong name": other} {
				t.Run(kind+" with "+nameKind, func(t *testing.T) {
					failure := errors.New("connection reset")
					src := &chunkReader{chunks: []chunk{{b: b, err: failure}}}

					r := format.NewCommitReader(src, name)
					_, err := r.Header()
					is.True(t, errors.Is(err, failure), "error is not the source's: "+errorString(err))
					is.True(t, !errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion), "error is one of the three")

					_, err = r.Header()
					is.True(t, errors.Is(err, failure), "error is not sticky on Header: "+errorString(err))
					_, _, err = r.Next()
					is.True(t, errors.Is(err, failure), "error is not sticky on Next: "+errorString(err))
				})
			}
		}
	})

	t.Run("should read a 64 KiB valid record when the source returns io.EOF with its last bytes", func(t *testing.T) {
		hdr := record(1, testHeader())
		prefix, payload := exactChangeRecord(t, dropTable, 64<<10)
		b := join(hdr, prefix, payload)
		src := &chunkReader{chunks: []chunk{
			{b: join(hdr, prefix)},
			{b: payload, err: io.EOF},
		}}

		h, items, err := readAll2(src, nameOf(b))
		is.NotError(t, err)
		is.NotNil(t, h)
		is.Equal(t, 1, len(items))
		is.Equal(t, s4qlpb.Change_DropTable_case, items[0].change.WhichKind())
	})

	t.Run("should say where a refusal is", func(t *testing.T) {
		b := changeRecord(upsertRows("t", []uint32{0, 1, 0}, []*s4qlpb.Value{integer(1), integer(2), integer(3)}))
		_, _, err := readAll(b, nameOf(b))
		is.True(t, strings.HasSuffix(errorString(err), "malformed: record 2.upsert_rows.columns[2] lists column 0 twice"), errorString(err))

		b = changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)}, []*s4qlpb.Value{withUnknown(integer(1), 7, protowire.VarintType)}))
		_, _, err = readAll(b, nameOf(b))
		is.True(t, strings.HasSuffix(errorString(err), "needs a newer version of s4ql: record 2.upsert_rows.rows[1].values[0] holds field 7, which this version of s4ql does not know"), errorString(err))
	})

	t.Run("should skip an annotation of a kind it does not know", func(t *testing.T) {
		b := join(
			record(1, testHeader()),
			record(3, withUnknown(&s4qlpb.Annotation{}, 2, protowire.BytesType)),
			record(3, statement("select 1")),
		)
		_, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.Equal(t, 1, len(items))
		is.Equal(t, "select 1", items[0].annotation.GetStatement().GetSql())
	})

	t.Run("should skip an empty annotation", func(t *testing.T) {
		b := join(record(1, testHeader()), record(3, &s4qlpb.Annotation{}))
		_, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.Equal(t, 0, len(items))
	})

	t.Run("should hand out an annotation with fields it does not know, at any depth", func(t *testing.T) {
		a := oldStatement("select ?", withUnknown(&s4qlpb.Value{}, 6, protowire.VarintType), withUnknown(integer(1), 7, protowire.BytesType))
		withUnknown(a, 9, protowire.Fixed64Type)
		withUnknown(a.GetStatement(), 3, protowire.VarintType)
		b := join(record(1, testHeader()), record(3, a))
		_, items, err := readAll(b, nameOf(b))
		is.NotError(t, err)
		is.Equal(t, 1, len(items))
		is.True(t, proto.Equal(a, items[0].annotation), "annotation differs")
	})

	newer := []struct {
		name string
		b    []byte
	}{
		{name: "should refuse version 1 as newer", b: join(record(1, header(1, format.EmptyLog[:], time.Unix(0, 0))))},
		{name: "should refuse a field it does not know in the commit object as newer", b: join(record(1, testHeader()), record(4, &s4qlpb.Null{}))},
		{name: "should refuse a field it does not know in the commit object as newer, also before the header", b: join(protowire.AppendVarint(protowire.AppendTag(nil, 5, protowire.VarintType), 1), record(1, testHeader()))},
		{name: "should refuse a field it does not know in the header as newer", b: join(record(1, withUnknown(testHeader(), 5, protowire.VarintType)))},
		{name: "should refuse a field it does not know in the commit time as newer", b: join(record(1, func() *s4qlpb.Header {
			h := testHeader()
			withUnknown(h.GetCommitTime(), 3, protowire.VarintType)
			return h
		}()))},
		{name: "should refuse a change of a kind it does not know as newer", b: changeRecord(withUnknown(&s4qlpb.Change{}, 8, protowire.BytesType))},
		{name: "should refuse a change with a known kind and a field it does not know as newer", b: changeRecord(withUnknown(dropTable("t"), 9, protowire.VarintType))},
		{name: "should refuse a field it does not know in create index as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createIndex("i", "t", ascending(0))
			withUnknown(c.GetCreateIndex(), 5, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in a column of an index as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createIndex("i", "t", ascending(0), descending(1))
			withUnknown(c.GetCreateIndex().GetColumns()[1], 3, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in drop index as newer", b: changeRecord(func() *s4qlpb.Change {
			c := dropIndex("i")
			withUnknown(c.GetDropIndex(), 2, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in create table as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a"}, []uint32{0})
			withUnknown(c.GetCreateTable(), 7, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in a foreign key as newer", b: changeRecord(func() *s4qlpb.Change {
			c := foreignKeys(createTable("t", []string{"a", "b"}, []uint32{0}), foreignKey("p", noAction, []uint32{1}, "x"))
			withUnknown(c.GetCreateTable().GetForeignKeys()[0], 7, protowire.VarintType)
			return c
		}())},
		{name: "should refuse an action of a foreign key that it does not know as newer", b: changeRecord(foreignKeys(createTable("t", []string{"a", "b"}, []uint32{0}), foreignKey("p", 4, []uint32{1}, "x")))},
		{name: "should refuse an action for an update of a foreign key that it does not know as newer", b: changeRecord(foreignKeys(createTable("t", []string{"a", "b"}, []uint32{0}), onUpdate(foreignKey("p", noAction, []uint32{1}, "x"), 2)))},
		{name: "should refuse a field it does not know in a constraint of uniqueness as newer", b: changeRecord(func() *s4qlpb.Change {
			c := unique(createTable("t", []string{"a", "b"}, []uint32{0}), 0, []uint32{1})
			withUnknown(c.GetCreateTable().GetUnique()[0], 2, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in a column as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a", "b"}, []uint32{0})
			withUnknown(c.GetCreateTable().GetColumns()[1], 4, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a default of a kind it does not know as newer", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, withUnknown(&s4qlpb.Value{}, 6, protowire.BytesType)))},
		{name: "should refuse a default with a known kind and a field it does not know as newer", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, withUnknown(integer(1), 7, protowire.VarintType)))},
		{name: "should refuse the default of the drafts before expressions, a value in field 4 of a column, as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a", "b"}, []uint32{0})
			b, err := proto.Marshal(integer(1))
			if err != nil {
				panic(err)
			}
			r := c.GetCreateTable().GetColumns()[1].ProtoReflect()
			r.SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 4, protowire.BytesType), b))
			return c
		}())},
		{name: "should refuse a node of a default of a kind it does not know as newer", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, withUnknown(&s4qlpb.Expression{}, 4, protowire.BytesType)))},
		{name: "should refuse a node of a kind it does not know as newer, also as an operand", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1,
			operation(add, literal(integer(1)), withUnknown(&s4qlpb.Expression{}, 4, protowire.BytesType))))},
		{name: "should refuse a node of a default with a known kind and a field it does not know as newer", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, withUnknown(chain(2), 5, protowire.VarintType)))},
		{name: "should refuse an operator it does not know as newer", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(unknownOperator, literal(integer(1)), literal(integer(2)))))},
		{name: "should refuse an operator it does not know as newer, also deep in a tree", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1,
			operation(add, literal(integer(1)), operation(negate, operation(s4qlpb.Operator(99), literal(integer(2)))))))},
		{name: "should refuse a function it does not know as newer", b: changeRecord(withExpression(everyType(), 3, call(unknownFunction, literal(text("a")))))},
		{name: "should refuse a function it does not know as newer, also as an argument", b: changeRecord(withExpression(everyType(), 3, call(lower, call(s4qlpb.Function(1000), literal(text("a"))))))},
		{name: "should refuse a function it does not know as newer, also with arguments that no known function takes", b: changeRecord(withExpression(everyType(), 3, call(unknownFunction)))},
		{name: "should refuse a field it does not know in an operation as newer", b: changeRecord(func() *s4qlpb.Change {
			e := chain(2)
			withUnknown(e.GetOperation(), 3, protowire.VarintType)
			return withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, e)
		}())},
		{name: "should refuse a field it does not know in a call as newer", b: changeRecord(func() *s4qlpb.Change {
			e := call(lower, literal(text("a")))
			withUnknown(e.GetCall(), 3, protowire.VarintType)
			return withExpression(everyType(), 3, e)
		}())},
		{name: "should refuse a literal of a kind it does not know in a tree as newer", b: changeRecord(withExpression(everyType(), 3, call(lower, literal(withUnknown(&s4qlpb.Value{}, 6, protowire.BytesType)))))},
		{name: "should refuse a type it does not know as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a"}, []uint32{0})
			c.GetCreateTable().GetColumns()[0].SetType(s4qlpb.Type(6))
			return c
		}())},
		{name: "should refuse a field it does not know in add column as newer", b: changeRecord(func() *s4qlpb.Change {
			c := addColumn("t", "b", s4qlpb.Type_TYPE_INT, nil)
			withUnknown(c.GetAddColumn(), 4, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in the column of add column as newer", b: changeRecord(func() *s4qlpb.Change {
			c := addColumn("t", "b", s4qlpb.Type_TYPE_INT, nil)
			withUnknown(c.GetAddColumn().GetColumn(), 6, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in rename column as newer", b: changeRecord(func() *s4qlpb.Change {
			c := renameColumn("t", 1, "b")
			withUnknown(c.GetRenameColumn(), 4, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in rename table as newer", b: changeRecord(func() *s4qlpb.Change {
			c := renameTable("t", "u")
			withUnknown(c.GetRenameTable(), 3, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in drop table as newer", b: changeRecord(func() *s4qlpb.Change {
			c := dropTable("t")
			withUnknown(c.GetDropTable(), 2, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in upsert rows as newer", b: changeRecord(func() *s4qlpb.Change {
			c := upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)})
			withUnknown(c.GetUpsertRows(), 4, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in a row as newer", b: changeRecord(func() *s4qlpb.Change {
			c := upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)})
			withUnknown(c.GetUpsertRows().GetRows()[0], 2, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a value of a kind it does not know as newer", b: changeRecord(upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1), withUnknown(&s4qlpb.Value{}, 6, protowire.BytesType)}))},
		{name: "should refuse a value with a known kind and a field it does not know as newer", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{withUnknown(integer(1), 7, protowire.VarintType)}))},
		{name: "should refuse a null with a field it does not know as newer", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{func() *s4qlpb.Value {
			v := null()
			withUnknown(v.GetNull(), 1, protowire.VarintType)
			return v
		}()}))},
		{name: "should refuse a field it does not know in delete rows as newer", b: changeRecord(func() *s4qlpb.Change {
			c := deleteRows("t", []*s4qlpb.Value{integer(1)})
			withUnknown(c.GetDeleteRows(), 3, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in a primary key as newer", b: changeRecord(func() *s4qlpb.Change {
			c := deleteRows("t", []*s4qlpb.Value{integer(1)})
			withUnknown(c.GetDeleteRows().GetPrimaryKeys()[0], 2, protowire.VarintType)
			return c
		}())},
	}
	for _, test := range newer {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := readAll(test.b, nameOf(test.b))
			is.True(t, errors.Is(err, format.ErrNewerVersion), "error is not newer version: "+errorString(err))
			is.True(t, !errors.Is(err, format.ErrMalformed), "error is malformed")
			is.True(t, !errors.Is(err, format.ErrNameMismatch), "error is a mismatch")
		})
	}

	malformed := []struct {
		name string
		b    []byte
		// why it is refused, as the error says it.
		why string
	}{
		{name: "should refuse no bytes", b: nil, why: "commit object has no header"},
		{name: "should refuse a change before the header", b: join(record(2, dropTable("t")), record(1, testHeader())), why: "commit object does not start with its header"},
		{name: "should refuse an annotation before the header", b: join(record(3, statement("select 1")), record(1, testHeader())), why: "commit object does not start with its header"},
		{name: "should refuse only a change", b: join(record(2, dropTable("t"))), why: "commit object does not start with its header"},
		{name: "should refuse a header given twice", b: join(record(1, testHeader()), record(1, testHeader())), why: "record 2 is a second header"},
		{name: "should refuse a header given twice after a change", b: join(record(1, testHeader()), record(2, dropTable("t")), record(1, testHeader())), why: "record 3 is a second header"},
		{name: "should refuse a header without a version", b: join(record(1, func() *s4qlpb.Header {
			h := testHeader()
			h.ClearVersion()
			return h
		}())), why: "header has no version"},
		{name: "should refuse a header without a parent", b: join(record(1, header(0, nil, time.Unix(0, 0)))), why: "header has no parent"},
		{name: "should refuse a parent of 31 bytes", b: join(record(1, header(0, make([]byte, 31), time.Unix(0, 0)))), why: "header.parent is 31 bytes, not 32"},
		{name: "should refuse a parent of 33 bytes", b: join(record(1, header(0, make([]byte, 33), time.Unix(0, 0)))), why: "header.parent is 33 bytes, not 32"},
		{name: "should refuse a header without a commit time", b: join(record(1, func() *s4qlpb.Header {
			h := testHeader()
			h.ClearCommitTime()
			return h
		}())), why: "header has no commit time"},
		{name: "should refuse a header without a random value", b: join(record(1, func() *s4qlpb.Header {
			h := testHeader()
			h.ClearRandom()
			return h
		}())), why: "header has no random value"},
		{name: "should refuse an empty random value", b: join(record(1, withRandom(testHeader(), nil))), why: "header.random is 0 bytes, not 16"},
		{name: "should refuse a random value of 15 bytes", b: join(record(1, withRandom(testHeader(), make([]byte, 15)))), why: "header.random is 15 bytes, not 16"},
		{name: "should refuse a random value of 17 bytes", b: join(record(1, withRandom(testHeader(), make([]byte, 17)))), why: "header.random is 17 bytes, not 16"},
		{name: "should refuse a random value of 32 bytes", b: join(record(1, withRandom(testHeader(), make([]byte, 32)))), why: "header.random is 32 bytes, not 16"},
		{name: "should refuse a commit time that is not valid", b: join(record(1, func() *s4qlpb.Header {
			h := testHeader()
			h.SetCommitTime(&timestamppb.Timestamp{Seconds: 1, Nanos: 1_000_000_000})
			return h
		}())), why: "header.commit_time is not valid"},
		{name: "should refuse a header that is not Protocol Buffers", b: join(protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte{0xff})), why: "cannot parse invalid wire-format data"},
		{name: "should refuse a change record with the wire type of a fixed 32-bit number", b: func() []byte {
			b := record(2, dropTable("t"))
			b[0] = byte(protowire.EncodeTag(2, protowire.Fixed32Type))
			return join(record(1, testHeader()), b)
		}(), why: "record 2 is field 2 with wire type 5, not a message"},
		{name: "should refuse a record that is not a message", b: join(record(1, testHeader()), protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), 1)), why: "record 2 is field 2 with wire type 0, not a message"},
		{name: "should refuse a tag with an invalid wire type", b: join(record(1, testHeader()), []byte{0x17}), why: "record 2 has an invalid tag 23"},
		{name: "should refuse a tag with field number 0", b: join(record(1, testHeader()), []byte{0x02, 0x00}), why: "record 2 has an invalid tag 2"},
		{name: "should refuse a tag that is too long", b: join(record(1, testHeader()), bytes.Repeat([]byte{0xff}, 11)), why: "the tag of a record: binary: varint overflows a 64-bit integer"},
		{name: "should refuse a record that is cut short", b: func() []byte {
			b := join(record(1, testHeader()), record(2, dropTable("t")))
			return b[:len(b)-2]
		}(), why: "commit object ends inside record 2"},
		{name: "should refuse a header that is cut short", b: record(1, testHeader())[:20], why: "commit object ends inside record 1"},
		{name: "should refuse a length that is cut short", b: join(record(1, testHeader()), []byte{0x12, 0x80}), why: "commit object ends inside record 2 length"},
		{name: "should refuse a record above the limit", b: join(record(1, testHeader()), protowire.AppendVarint([]byte{0x12}, format.MaxRecordSize+1)), why: "record 2 is 2147483648 bytes, above the limit of 2147483647"},
		{name: "should refuse a record whose length is far more than what follows", b: join(record(1, testHeader()), protowire.AppendVarint([]byte{0x12}, format.MaxRecordSize), []byte{1, 2, 3}), why: "commit object ends inside record 2"},
		{name: "should refuse an empty change", b: changeRecord(&s4qlpb.Change{}), why: "record 2 has no kind"},
		{name: "should refuse a change that is not Protocol Buffers", b: join(record(1, testHeader()), protowire.AppendBytes([]byte{0x12}, []byte{0x0a, 0x05})), why: "cannot parse invalid wire-format data"},
		{name: "should refuse a create table without a name", b: changeRecord(createTable("", []string{"a"}, []uint32{0})), why: "create_table.table is empty"},
		{name: "should refuse a create table whose name holds NUL", b: changeRecord(createTable("t\x00u", []string{"a"}, []uint32{0})), why: `create_table.table "t\x00u" holds the character NUL`},
		{name: "should refuse a create table without columns", b: changeRecord(createTable("t", nil, []uint32{0})), why: "has no columns"},
		{name: "should refuse a column without a name", b: changeRecord(createTable("t", []string{"a", ""}, []uint32{0})), why: "columns[1].name is empty"},
		{name: "should refuse a column whose name holds NUL", b: changeRecord(createTable("t", []string{"a\x00"}, []uint32{0})), why: "holds the character NUL"},
		{name: "should refuse two columns with the same name", b: changeRecord(createTable("t", []string{"a", "b", "a"}, []uint32{0})), why: "columns[2] has the name \"a\", as column 0 does"},
		{name: "should refuse two columns whose names differ only in the case of ASCII letters", b: changeRecord(createTable("t", []string{"Ab", "aB"}, []uint32{0})), why: "columns[1] has the name \"aB\", as column 0 does"},
		{name: "should refuse a column without a type", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a"}, []uint32{0})
			c.GetCreateTable().GetColumns()[0].ClearType()
			return c
		}()), why: "columns[0] has no type"},
		{name: "should refuse a column of TYPE_UNSPECIFIED", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a"}, []uint32{0})
			c.GetCreateTable().GetColumns()[0].SetType(s4qlpb.Type_TYPE_UNSPECIFIED)
			return c
		}()), why: "columns[0] has no type"},
		{name: "should refuse an empty primary key", b: changeRecord(createTable("t", []string{"a"}, nil)), why: "has no primary key"},
		{name: "should refuse a primary key that lists a column twice", b: changeRecord(createTable("t", []string{"a", "b"}, []uint32{1, 0, 1})), why: "primary_key[2] lists column 1 twice"},
		{name: "should refuse a primary key that points outside the columns", b: changeRecord(createTable("t", []string{"a", "b"}, []uint32{2})), why: "primary_key[0] is column 2 of 2"},
		{name: "should refuse a primary-key column that takes NULL", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a", "b"}, []uint32{0, 1})
			c.GetCreateTable().GetColumns()[1].SetNullable(true)
			return c
		}()), why: "primary_key[1] is column 1, which takes NULL"},
		{name: "should refuse a constraint of uniqueness without columns", b: changeRecord(unique(createTable("t", []string{"a", "b"}, []uint32{0}), 0, []uint32{1}, nil)), why: "unique[1] has no columns"},
		{name: "should refuse a constraint of uniqueness that points outside the columns", b: changeRecord(unique(createTable("t", []string{"a", "b"}, []uint32{0}), 0, []uint32{1, 2})), why: "unique[0].columns[1] is column 2 of 2"},
		{name: "should refuse a constraint of uniqueness that lists a column twice", b: changeRecord(unique(createTable("t", []string{"a", "b"}, []uint32{0}), 0, []uint32{1, 0, 1})), why: "unique[0].columns[2] lists column 1 twice"},
		{name: "should refuse a constraint of uniqueness of the primary key", b: changeRecord(unique(createTable("t", []string{"a", "b"}, []uint32{0, 1}), 0, []uint32{1, 0}, []uint32{0, 1})), why: "unique[1] has the columns of the primary key"},
		{name: "should refuse a constraint of uniqueness that is there twice", b: changeRecord(unique(createTable("t", []string{"a", "b"}, []uint32{0}), 0, []uint32{1, 0}, []uint32{1}, []uint32{1, 0})), why: "unique[2] has the columns of constraint 0"},
		{name: "should refuse more constraints before the primary key than there are", b: changeRecord(unique(createTable("t", []string{"a", "b"}, []uint32{0}), 2, []uint32{1})), why: "unique_before_primary_key is 2 of 1"},
		{name: "should refuse a constraint after a primary key of one INTEGER column", b: changeRecord(unique(createTypedTable("t", []string{"a", "b"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_INT}, []uint32{0}), 0, []uint32{1})), why: "unique_before_primary_key is 0 of 1 for a primary key of one INTEGER column"},
		{name: "should refuse a foreign key without columns", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1}, "x"), foreignKey("p", noAction, nil))), why: "foreign_keys[1] has no columns"},
		{name: "should refuse a foreign key that points outside the columns", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1, 2}, "x", "y"))), why: "foreign_keys[0].columns[1] is column 2 of 2"},
		{name: "should refuse a foreign key that lists a column twice", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1, 1}, "x", "y"))), why: "foreign_keys[0].columns[1] lists column 1 twice"},
		{name: "should refuse a foreign key of two columns that is not a constraint of the table", b: changeRecord(func() *s4qlpb.Change {
			c := foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1, 0}, "x", "y"))
			c.GetCreateTable().GetForeignKeys()[0].ClearTableConstraint()
			return c
		}()), why: "foreign_keys[0] has 2 columns, and is not a constraint of the table"},
		{name: "should refuse a foreign key without a parent", b: changeRecord(foreignKeys(twoColumns(), foreignKey("", noAction, []uint32{1}, "x"))), why: "foreign_keys[0].parent is empty"},
		{name: "should refuse a foreign key with fewer parent columns than columns", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1, 0}, "x"))), why: "foreign_keys[0] has 1 parent columns for 2 columns"},
		{name: "should refuse a foreign key with a parent column without a name", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1, 0}, "x", ""))), why: "foreign_keys[0].parent_columns[1] is empty"},
		{name: "should refuse a foreign key with a parent column twice, in any case of its letters", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", noAction, []uint32{1, 0}, "x", "X"))), why: `foreign_keys[0].parent_columns[1] lists the column "X" twice`},
		{name: "should refuse a foreign key without an action", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", 0, []uint32{1}, "x"))), why: "foreign_keys[0] has no action for a delete"},
		{name: "should refuse a foreign key that sets a column to NULL that does not take it", b: changeRecord(foreignKeys(twoColumns(), foreignKey("p", setNull, []uint32{0}, "x"))), why: "foreign_keys[0].columns[0] is column 0, which does not take NULL, and is set to it"},
		{name: "should refuse a default without a kind", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, &s4qlpb.Value{})), why: "columns[1].default.literal has no kind"},
		{name: "should refuse a default that is a real for a column of type INT", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, realValue(1))), why: "columns[1].default.literal is a value of kind real, which a column of type TYPE_INT does not hold"},
		{name: "should refuse a default that is text for a column of type INTEGER", b: changeRecord(withDefault(createTypedTable("t", []string{"a"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INTEGER}, []uint32{0}), 0, text("1"))), why: "columns[0].default.literal is a value of kind text, which a column of type TYPE_INTEGER does not hold"},
		{name: "should refuse a default that is an integer for a column of type REAL", b: changeRecord(withDefault(everyType(), 2, integer(1))), why: "columns[2].default.literal is a value of kind integer, which a column of type TYPE_REAL does not hold"},
		{name: "should refuse a default that is a blob for a column of type TEXT", b: changeRecord(withDefault(everyType(), 3, blob([]byte("a")))), why: "columns[3].default.literal is a value of kind blob, which a column of type TYPE_TEXT does not hold"},
		{name: "should refuse a default that is text for a column of type BLOB", b: changeRecord(withDefault(everyType(), 4, text("a"))), why: "columns[4].default.literal is a value of kind text, which a column of type TYPE_BLOB does not hold"},
		{name: "should refuse a default that is a real that is NaN", b: changeRecord(withDefault(everyType(), 2, realValue(math.NaN()))), why: "columns[2].default.literal is a real that is NaN"},
		{name: "should refuse a default that is a real that is infinite", b: changeRecord(withDefault(everyType(), 2, realValue(math.Inf(1)))), why: "columns[2].default.literal is a real that is infinite"},
		{name: "should refuse a default that is a real that is -0.0", b: changeRecord(withDefault(everyType(), 2, realValue(math.Copysign(0, -1)))), why: "columns[2].default.literal is a real that is -0.0"},
		{name: "should refuse a default that is text with the character NUL", b: changeRecord(withDefault(everyType(), 3, text("a\x00b"))), why: "columns[3].default.literal is text that holds the character NUL"},
		{name: "should refuse a default that is text that is not valid UTF-8", b: changeRecord(rawChange(1, join(
			protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("t")),
			protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), join(
				protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("a")),
				protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), uint64(s4qlpb.Type_TYPE_TEXT)),
				protowire.AppendBytes(protowire.AppendTag(nil, 5, protowire.BytesType),
					protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType),
						protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), []byte("\xff")))),
			)),
			protowire.AppendVarint(protowire.AppendTag(nil, 3, protowire.VarintType), 0),
		))), why: "record 2: string field contains invalid UTF-8"},
		{name: "should refuse a default without a kind of node", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, &s4qlpb.Expression{})), why: "columns[1].default has no kind"},
		{name: "should refuse an operand without a kind of node", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(add, literal(integer(1)), &s4qlpb.Expression{}))),
			why: "columns[1].default.operation.operands[1] has no kind"},
		{name: "should refuse an operation without an operator", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1,
			s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operands: []*s4qlpb.Expression{literal(integer(1)), literal(integer(2))}}.Build()}.Build())),
			why: "columns[1].default.operation has no operator"},
		{name: "should refuse an operation of the unspecified operator", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(s4qlpb.Operator_OPERATOR_UNSPECIFIED, literal(integer(1))))),
			why: "columns[1].default.operation has no operator"},
		{name: "should refuse a call without a function", b: changeRecord(withExpression(everyType(), 3,
			s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Arguments: []*s4qlpb.Expression{literal(text("a"))}}.Build()}.Build())),
			why: "columns[3].default.call has no function"},
		{name: "should refuse an empty operation", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, s4qlpb.Expression_builder{Operation: &s4qlpb.Operation{}}.Build())),
			why: "columns[1].default.operation has no operator"},
		{name: "should refuse an empty call", b: changeRecord(withExpression(everyType(), 3, s4qlpb.Expression_builder{Call: &s4qlpb.Call{}}.Build())), why: "columns[3].default.call has no function"},
		{name: "should refuse a negation of two operands", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(negate, literal(integer(1)), literal(integer(2))))),
			why: "columns[1].default.operation has 2 operands, and OPERATOR_NEGATE takes 1"},
		{name: "should refuse a negation of no operand", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(negate))),
			why: "columns[1].default.operation has 0 operands, and OPERATOR_NEGATE takes 1"},
		{name: "should refuse a sum of one operand", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(add, literal(integer(1))))),
			why: "columns[1].default.operation has 1 operands, and OPERATOR_ADD takes 2"},
		{name: "should refuse a quotient of three operands", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(divide, literal(integer(1)), literal(integer(2)), literal(integer(3))))),
			why: "columns[1].default.operation has 3 operands, and OPERATOR_DIVIDE takes 2"},
		{name: "should refuse a concatenation of one operand", b: changeRecord(withExpression(everyType(), 3, operation(concatenate, literal(text("a"))))),
			why: "columns[3].default.operation has 1 operands, and OPERATOR_CONCATENATE takes 2"},
		{name: "should refuse a call of lower with two arguments", b: changeRecord(withExpression(everyType(), 3, call(lower, literal(text("a")), literal(text("b"))))),
			why: "columns[3].default.call has 2 arguments, and FUNCTION_LOWER takes 1"},
		{name: "should refuse a call of hex without an argument", b: changeRecord(withExpression(everyType(), 3, call(hexOf))),
			why: "columns[3].default.call has 0 arguments, and FUNCTION_HEX takes 1"},
		{name: "should refuse a call of strftime with two arguments", b: changeRecord(withExpression(everyType(), 3, call(strftime, literal(text("%Y")), literal(text("now"))))),
			why: "columns[3].default.call has 2 arguments, and FUNCTION_STRFTIME takes 1"},
		{name: "should refuse a call of strftime without an argument", b: changeRecord(withExpression(everyType(), 3, call(strftime))),
			why: "columns[3].default.call has 0 arguments, and FUNCTION_STRFTIME takes 1"},
		{name: "should refuse a call of randomblob with two arguments", b: changeRecord(withExpression(everyType(), 4, call(randomblob, literal(integer(16)), literal(integer(1))))),
			why: "columns[4].default.call has 2 arguments, and FUNCTION_RANDOMBLOB takes 1"},
		{name: "should refuse a call of date with an argument", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_DATE, literal(text("now"))))),
			why: "columns[3].default.call has 1 arguments, and FUNCTION_DATE takes 0"},
		{name: "should refuse a call of unixepoch with an argument", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, call(s4qlpb.Function_FUNCTION_UNIXEPOCH, literal(text("now"))))),
			why: "columns[1].default.call has 1 arguments, and FUNCTION_UNIXEPOCH takes 0"},
		{name: "should refuse a call of datetime as an operand of a sum", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(add, call(s4qlpb.Function_FUNCTION_DATETIME), literal(integer(1))))),
			why: "columns[1].default.operation.operands[0] is of type text, which OPERATOR_ADD does not take"},
		{name: "should refuse a call of julianday as the default of a column of type INT", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, call(s4qlpb.Function_FUNCTION_JULIANDAY))),
			why: "columns[1].default is an expression of type real, which a column of type TYPE_INT does not hold"},
		{name: "should refuse a call of time as the default of a column of type BLOB", b: changeRecord(withExpression(everyType(), 4, call(s4qlpb.Function_FUNCTION_TIME))),
			why: "columns[4].default is an expression of type text, which a column of type TYPE_BLOB does not hold"},
		{name: "should refuse text as an operand of a sum", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(add, literal(integer(1)), literal(text("1"))))),
			why: "columns[1].default.operation.operands[1] is of type text, which OPERATOR_ADD does not take"},
		{name: "should refuse a blob as the operand of a negation", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(negate, literal(blob([]byte{1}))))),
			why: "columns[1].default.operation.operands[0] is of type blob, which OPERATOR_NEGATE does not take"},
		{name: "should refuse a call as an operand of a product", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(multiply, call(hexOf, literal(text("1"))), literal(integer(2))))),
			why: "columns[1].default.operation.operands[0] is of type text, which OPERATOR_MULTIPLY does not take"},
		{name: "should refuse an integer as an operand of a concatenation", b: changeRecord(withExpression(everyType(), 3, operation(concatenate, literal(integer(1)), literal(text("a"))))),
			why: "columns[3].default.operation.operands[0] is of type integer, which OPERATOR_CONCATENATE does not take"},
		{name: "should refuse a blob as an operand of a concatenation", b: changeRecord(withExpression(everyType(), 3, operation(concatenate, literal(text("a")), literal(blob([]byte{1}))))),
			why: "columns[3].default.operation.operands[1] is of type blob, which OPERATOR_CONCATENATE does not take"},
		{name: "should refuse a sum as an operand of a concatenation", b: changeRecord(withExpression(everyType(), 3, operation(concatenate, literal(text("a")), chain(2)))),
			why: "columns[3].default.operation.operands[1] is of type integer, which OPERATOR_CONCATENATE does not take"},
		{name: "should refuse a blob as the argument of lower", b: changeRecord(withExpression(everyType(), 3, call(lower, literal(blob([]byte{1}))))),
			why: "columns[3].default.call.arguments[0] is of type blob, which FUNCTION_LOWER does not take"},
		{name: "should refuse a real as the argument of hex", b: changeRecord(withExpression(everyType(), 3, call(hexOf, literal(realValue(1.5))))),
			why: "columns[3].default.call.arguments[0] is of type real, which FUNCTION_HEX does not take"},
		{name: "should refuse a blob as the argument of strftime", b: changeRecord(withExpression(everyType(), 3, call(strftime, literal(blob([]byte("%Y")))))),
			why: "columns[3].default.call.arguments[0] is of type blob, which FUNCTION_STRFTIME does not take"},
		{name: "should refuse an integer as the argument of strftime", b: changeRecord(withExpression(everyType(), 3, call(strftime, literal(integer(1))))),
			why: "columns[3].default.call.arguments[0] is of type integer, which FUNCTION_STRFTIME does not take"},
		{name: "should refuse text as the argument of randomblob", b: changeRecord(withExpression(everyType(), 4, call(randomblob, literal(text("16"))))),
			why: "columns[4].default.call.arguments[0] is of type text, which FUNCTION_RANDOMBLOB does not take"},
		{name: "should refuse a real as the argument of randomblob", b: changeRecord(withExpression(everyType(), 4, call(randomblob, literal(realValue(16))))),
			why: "columns[4].default.call.arguments[0] is of type real, which FUNCTION_RANDOMBLOB does not take"},
		{name: "should refuse a blob as the argument of randomblob", b: changeRecord(withExpression(everyType(), 4, call(randomblob, call(randomblob, literal(integer(1)))))),
			why: "columns[4].default.call.arguments[0] is of type blob, which FUNCTION_RANDOMBLOB does not take"},
		{name: "should refuse a call of randomblob as the argument of lower", b: changeRecord(withExpression(everyType(), 3, call(lower, call(randomblob, literal(integer(1)))))),
			why: "columns[3].default.call.arguments[0] is of type blob, which FUNCTION_LOWER does not take"},
		{name: "should refuse a call of strftime as an operand of a sum", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(add, call(strftime, literal(text("%s"))), literal(integer(1))))),
			why: "columns[1].default.operation.operands[0] is of type text, which OPERATOR_ADD does not take"},
		{name: "should refuse a call of randomblob as the default of a column of type TEXT", b: changeRecord(withExpression(everyType(), 3, call(randomblob, literal(integer(16))))),
			why: "columns[3].default is an expression of type blob, which a column of type TYPE_TEXT does not hold"},
		{name: "should refuse a call of strftime as the default of a column of type BLOB", b: changeRecord(withExpression(everyType(), 4, call(strftime, literal(text("%Y"))))),
			why: "columns[4].default is an expression of type text, which a column of type TYPE_BLOB does not hold"},
		{name: "should refuse a comparison as a default", b: changeRecord(withExpression(everyType(), 0, operation(equal, literal(integer(1)), literal(integer(1))))),
			why: "columns[0].default is an expression of type condition, which a column of type TYPE_INT does not hold"},
		{name: "should refuse a comparison of one operand", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(equal, literal(integer(1))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation has 1 operands, and OPERATOR_EQUAL takes 2"},
		{name: "should refuse a comparison of two types", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(less, literal(integer(1)), literal(realValue(1.5))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation.operands[1] is of type real, which OPERATOR_LESS does not take"},
		{name: "should refuse a test for NULL of two operands", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(isNull, literal(integer(1)), literal(integer(1))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation has 2 operands, and OPERATOR_IS_NULL takes 1"},
		{name: "should refuse IN of one operand", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(in, literal(integer(1))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation has 1 operands, and OPERATOR_IN takes 2 or more"},
		{name: "should refuse IN of a list of another type", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(notIn, literal(integer(1)), literal(integer(1)), literal(text("a"))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation.operands[2] is of type text, which OPERATOR_NOT_IN does not take"},
		{name: "should refuse AND of one condition", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(and, operation(equal, literal(integer(1)), literal(integer(1)))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation has 1 operands, and OPERATOR_AND takes 2 or more"},
		{name: "should refuse AND of a value", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(and, operation(equal, literal(integer(1)), literal(integer(1))), literal(integer(1))), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].operation.operands[1] is of type integer, which OPERATOR_AND does not take"},
		{name: "should refuse a CASE of one operand", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(equal, literal(integer(1)), literal(integer(1)))))),
			why: "columns[0].default.operation has 1 operands, and OPERATOR_CASE takes 2 or more"},
		{name: "should refuse a CASE whose condition is a value", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, literal(integer(1)), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0] is of type integer, which OPERATOR_CASE does not take there"},
		{name: "should refuse a CASE whose value is a condition", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, operation(equal, literal(integer(1)), literal(integer(1))), operation(equal, literal(integer(1)), literal(integer(1)))))),
			why: "columns[0].default.operation.operands[1] is of type condition, which OPERATOR_CASE does not take there"},
		{name: "should refuse a CASE whose condition is NULL", b: changeRecord(withExpression(everyType(), 0, operation(caseWhen, literal(null()), literal(integer(1))))),
			why: "columns[0].default.operation.operands[0].literal is NULL, which only a comparison, a test for NULL, a choice, typeof, and a cast take"},
		{name: "should refuse a CASE of two operands with an operand", b: changeRecord(withExpression(everyType(), 0, operation(caseOf, literal(integer(1)), literal(integer(1))))),
			why: "columns[0].default.operation has 2 operands, and OPERATOR_CASE_OF takes 3 or more"},
		{name: "should refuse a CASE whose operand is compared with another type", b: changeRecord(withExpression(everyType(), 0, operation(caseOf, literal(integer(1)), literal(text("a")), literal(integer(1))))),
			why: "columns[0].default.operation.operands[1] is of type text, which OPERATOR_CASE_OF does not take there"},
		{name: "should refuse a CASE of values of several types", b: changeRecord(withExpression(everyType(), 0, operation(caseOf, literal(text("a")), literal(text("a")), literal(integer(1)), literal(realValue(1.5))))),
			why: "columns[0].default is an expression of type integer or real, which a column of type TYPE_INT does not hold"},
		{name: "should refuse a CASE of values of a number and a text in arithmetic", b: changeRecord(withExpression(everyType(), 0, operation(negate, operation(caseOf, literal(text("a")), literal(text("a")), literal(integer(1)), literal(text("a")))))),
			why: "columns[0].default.operation.operands[0] is of type several, which OPERATOR_NEGATE does not take"},
		{name: "should refuse coalesce of one argument", b: changeRecord(withExpression(everyType(), 0, call(coalesce, literal(integer(1))))),
			why: "columns[0].default.call has 1 arguments, and FUNCTION_COALESCE takes 2 or more"},
		{name: "should refuse ifnull of three arguments", b: changeRecord(withExpression(everyType(), 0, call(ifnull, literal(integer(1)), literal(integer(1)), literal(integer(1))))),
			why: "columns[0].default.call has 3 arguments, and FUNCTION_IFNULL takes 2"},
		{name: "should refuse coalesce of a condition", b: changeRecord(withExpression(everyType(), 0, call(coalesce, literal(integer(1)), operation(equal, literal(integer(1)), literal(integer(1)))))),
			why: "columns[0].default.call.arguments[1] is of type condition, which FUNCTION_COALESCE does not take there"},
		{name: "should refuse substr of one argument", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_SUBSTR, literal(text("a"))))),
			why: "columns[3].default.call has 1 arguments, and FUNCTION_SUBSTR takes 2 or 3"},
		{name: "should refuse trim of three arguments", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_TRIM, literal(text("a")), literal(text("a")), literal(text("a"))))),
			why: "columns[3].default.call has 3 arguments, and FUNCTION_TRIM takes 1 or 2"},
		{name: "should refuse char without an argument", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_CHAR))),
			why: "columns[3].default.call has 0 arguments, and FUNCTION_CHAR takes 1 or more"},
		{name: "should refuse length of a number", b: changeRecord(withExpression(everyType(), 0, call(s4qlpb.Function_FUNCTION_LENGTH, literal(integer(1))))),
			why: "columns[0].default.call.arguments[0] is of type integer, which FUNCTION_LENGTH does not take"},
		{name: "should refuse a real as the last of many arguments of char", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_CHAR, literal(integer(65)), literal(integer(66)), literal(realValue(67))))),
			why: "columns[3].default.call.arguments[2] is of type real, which FUNCTION_CHAR does not take"},
		{name: "should refuse instr of a text and a blob", b: changeRecord(withExpression(everyType(), 0, call(s4qlpb.Function_FUNCTION_INSTR, literal(text("a")), literal(blob([]byte("a")))))),
			why: "columns[0].default.call.arguments[1] is of type blob, which FUNCTION_INSTR does not take"},
		{name: "should refuse NULL as an argument of length", b: changeRecord(withExpression(everyType(), 0, call(s4qlpb.Function_FUNCTION_LENGTH, literal(null())))),
			why: "columns[0].default.call.arguments[0].literal is NULL, which only a comparison, a test for NULL, a choice, typeof, and a cast take"},
		{name: "should refuse a condition as an argument of typeof", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_TYPEOF, operation(equal, literal(integer(1)), literal(integer(1)))))),
			why: "columns[3].default.call.arguments[0] is of type condition, which FUNCTION_TYPEOF does not take"},
		{name: "should refuse the part of a blob as the default of a column of type TEXT", b: changeRecord(withExpression(everyType(), 3, call(s4qlpb.Function_FUNCTION_SUBSTR, literal(blob([]byte("a"))), literal(integer(1))))),
			why: "columns[3].default is an expression of type blob, which a column of type TYPE_TEXT does not hold"},
		{name: "should refuse abs of a real as the default of a column of type INT", b: changeRecord(withExpression(everyType(), 0, call(s4qlpb.Function_FUNCTION_ABS, literal(realValue(1.5))))),
			why: "columns[0].default is an expression of type real, which a column of type TYPE_INT does not hold"},
		{name: "should refuse max of two types", b: changeRecord(withExpression(everyType(), 2, call(s4qlpb.Function_FUNCTION_MAX, literal(realValue(1.5)), literal(integer(1))))),
			why: "columns[2].default.call.arguments[1] is of type integer, which FUNCTION_MAX does not take"},
		{name: "should refuse min of one argument", b: changeRecord(withExpression(everyType(), 0, call(s4qlpb.Function_FUNCTION_MIN, literal(integer(1))))),
			why: "columns[0].default.call has 1 arguments, and FUNCTION_MIN takes 2 or more"},
		{name: "should refuse nullif of two types", b: changeRecord(withExpression(everyType(), 0, call(nullif, literal(integer(1)), literal(realValue(1.5))))),
			why: "columns[0].default.call.arguments[1] is of type real, which FUNCTION_NULLIF does not take there"},
		{name: "should refuse iif without a condition", b: changeRecord(withExpression(everyType(), 0, call(iif, literal(integer(1)), literal(integer(1)), literal(integer(1))))),
			why: "columns[0].default.call.arguments[0] is of type integer, which FUNCTION_IIF does not take there"},
		{name: "should refuse coalesce of an integer and a real as the length of randomblob", b: changeRecord(withExpression(everyType(), 4, call(randomblob, call(coalesce, literal(integer(1)), literal(realValue(1.5)))))),
			why: "columns[4].default.call.arguments[0] is of type integer or real, which FUNCTION_RANDOMBLOB does not take"},
		{name: "should refuse NULL as an operand", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(add, literal(null()), literal(integer(1))))),
			why: "columns[1].default.operation.operands[0].literal is NULL, which only a comparison, a test for NULL, a choice, typeof, and a cast take"},
		{name: "should refuse NULL as an argument", b: changeRecord(withExpression(everyType(), 3, call(hexOf, literal(null())))),
			why: "columns[3].default.call.arguments[0].literal is NULL, which only a comparison, a test for NULL, a choice, typeof, and a cast take"},
		{name: "should refuse a literal without a kind as an operand", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, operation(negate, literal(&s4qlpb.Value{})))),
			why: "columns[1].default.operation.operands[0].literal has no kind"},
		{name: "should refuse an operand that is a real that is NaN", b: changeRecord(withExpression(everyType(), 2, operation(add, literal(realValue(1)), literal(realValue(math.NaN()))))),
			why: "columns[2].default.operation.operands[1].literal is a real that is NaN"},
		{name: "should refuse an operand that is a real that is infinite", b: changeRecord(withExpression(everyType(), 2, operation(negate, literal(realValue(math.Inf(1)))))),
			why: "columns[2].default.operation.operands[0].literal is a real that is infinite"},
		{name: "should refuse an argument that is text with the character NUL", b: changeRecord(withExpression(everyType(), 3, call(lower, literal(text("a\x00"))))),
			why: "columns[3].default.call.arguments[0].literal is text that holds the character NUL"},
		{name: "should refuse a tree of integers as the default of a column of type REAL", b: changeRecord(withExpression(everyType(), 2, chain(2))),
			why: "columns[2].default is an expression of type integer, which a column of type TYPE_REAL does not hold"},
		{name: "should refuse a tree with a real as the default of a column of type INT", b: changeRecord(withExpression(everyType(), 0, operation(add, literal(integer(1)), literal(realValue(0.5))))),
			why: "columns[0].default is an expression of type real, which a column of type TYPE_INT does not hold"},
		{name: "should refuse a tree of text as the default of a column of type INTEGER", b: changeRecord(withExpression(everyType(), 1, goqiteID())),
			why: "columns[1].default is an expression of type text, which a column of type TYPE_INTEGER does not hold"},
		{name: "should refuse a tree of text as the default of a column of type BLOB", b: changeRecord(withExpression(everyType(), 4, call(hexOf, literal(blob([]byte{1}))))),
			why: "columns[4].default is an expression of type text, which a column of type TYPE_BLOB does not hold"},
		{name: "should refuse a tree of integers as the default of a column of type TEXT", b: changeRecord(withExpression(everyType(), 3, operation(negate, chain(2)))),
			why: "columns[3].default is an expression of type integer, which a column of type TYPE_TEXT does not hold"},
		{name: "should refuse a tree that is 1001 nodes deep", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, chain(format.MaxExpressionDepth+1))),
			why: "is deeper than 1000 nodes"},
		{name: "should refuse a tree that is 1001 calls deep", b: changeRecord(withExpression(everyType(), 3, func() *s4qlpb.Expression {
			e := literal(text("a"))
			for range format.MaxExpressionDepth {
				e = call(lower, e)
			}
			return e
		}())), why: "is deeper than 1000 nodes"},
		{name: "should refuse a tree that is deeper than Protocol Buffers reads", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, chain(2*format.MaxExpressionDepth))),
			why: "exceeded maximum recursion depth"},
		{name: "should refuse a tree of 10,001 nodes", b: changeRecord(withExpression(createTable("t", []string{"a", "b"}, []uint32{0}), 1, wide(10_001))),
			why: "is node 10001 of its tree, above the limit of 10000"},
		{name: "should refuse a NULL in a primary key", b: changeRecord(deleteRows("t", []*s4qlpb.Value{null()})), why: "primary_keys[0].values[0] is NULL, which no primary-key column takes"},
		{name: "should refuse a NULL in a primary key of a batch after keys without one", b: changeRecord(deleteRows("t", []*s4qlpb.Value{integer(1), text("a")}, []*s4qlpb.Value{integer(2), null()})), why: "primary_keys[1].values[1] is NULL, which no primary-key column takes"},
		{name: "should refuse a drop table without a name", b: changeRecord(dropTable("")), why: "drop_table.table is empty"},
		{name: "should refuse a drop table whose name is not valid UTF-8", b: changeRecord(rawChange(2, protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("\xff")))), why: "record 2: string field contains invalid UTF-8"},
		{name: "should refuse a create index without a name", b: changeRecord(createIndex("", "t", ascending(0))), why: "create_index.index is empty"},
		{name: "should refuse a create index whose name holds NUL", b: changeRecord(createIndex("i\x00", "t", ascending(0))), why: "holds the character NUL"},
		{name: "should refuse a create index whose name is not valid UTF-8", b: changeRecord(rawChange(5, join(
			protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("\xff")),
			protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), []byte("t")),
			protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 0)),
		))), why: "record 2: string field contains invalid UTF-8"},
		{name: "should refuse a create index without a table name", b: changeRecord(createIndex("i", "", ascending(0))), why: "create_index.table is empty"},
		{name: "should refuse a create index whose table name holds NUL", b: changeRecord(createIndex("i", "\x00", ascending(0))), why: "holds the character NUL"},
		{name: "should refuse a create index with the name of its table", b: changeRecord(createIndex("t", "t", ascending(0))), why: "create_index.index \"t\" is the name of its table"},
		{name: "should refuse a create index whose name differs from the name of its table only in the case of ASCII letters", b: changeRecord(createIndex("Ab", "aB", ascending(0))), why: "create_index.index \"Ab\" is the name of its table"},
		{name: "should refuse a create index without columns", b: changeRecord(createIndex("i", "t")), why: "create_index has no columns"},
		{name: "should refuse a column of an index without a position", b: changeRecord(func() *s4qlpb.Change {
			c := createIndex("i", "t", ascending(0), descending(1))
			c.GetCreateIndex().GetColumns()[1].ClearColumn()
			return c
		}()), why: "columns[1] has no column"},
		{name: "should refuse a create index that lists a column twice", b: changeRecord(createIndex("i", "t", ascending(1), ascending(0), ascending(1))), why: "columns[2] lists column 1 twice"},
		{name: "should refuse a create index that lists a column twice, once in each direction", b: changeRecord(createIndex("i", "t", ascending(0), descending(0))), why: "columns[1] lists column 0 twice"},
		{name: "should refuse an empty create index", b: changeRecord(s4qlpb.Change_builder{CreateIndex: &s4qlpb.CreateIndex{}}.Build()), why: "create_index.index is empty"},
		{name: "should refuse a drop index without a name", b: changeRecord(dropIndex("")), why: "drop_index.index is empty"},
		{name: "should refuse a drop index whose name holds NUL", b: changeRecord(dropIndex("a\x00b")), why: "holds the character NUL"},
		{name: "should refuse a drop index whose name is not valid UTF-8", b: changeRecord(rawChange(6, protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("\xff")))), why: "record 2: string field contains invalid UTF-8"},
		{name: "should refuse a rename column without a table name", b: changeRecord(renameColumn("", 1, "b")), why: "rename_column.table is empty"},
		{name: "should refuse a rename column without a position", b: changeRecord(func() *s4qlpb.Change {
			c := renameColumn("t", 1, "b")
			c.GetRenameColumn().ClearColumn()
			return c
		}()), why: "rename_column has no column"},
		{name: "should refuse a rename column without a new name", b: changeRecord(renameColumn("t", 0, "")), why: "rename_column.name is empty"},
		{name: "should refuse a rename column whose new name holds NUL", b: changeRecord(renameColumn("t", 0, "a\x00")), why: "holds the character NUL"},
		{name: "should refuse a rename table without a table name", b: changeRecord(renameTable("", "u")), why: "rename_table.table is empty"},
		{name: "should refuse a rename table without a new name", b: changeRecord(renameTable("t", "")), why: "rename_table.name is empty"},
		{name: "should refuse a rename table whose new name holds NUL", b: changeRecord(renameTable("t", "\x00")), why: "holds the character NUL"},
		{name: "should refuse a rename table to its own name in another case of ASCII letters", b: changeRecord(renameTable("Ab", "aB")), why: "gives the table \"Ab\" its own name, \"aB\""},
		{name: "should refuse a rename column after an upserted row", b: join(changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)})), record(2, dropTable("u")), record(2, renameColumn("t", 0, "b"))), why: "record 4 renames after a change of a row"},
		{name: "should refuse a rename table after a deleted row", b: join(changeRecord(deleteRows("t", []*s4qlpb.Value{integer(1)})), record(2, renameTable("t", "u"))), why: "record 3 renames after a change of a row"},
		{name: "should refuse an empty add column", b: changeRecord(s4qlpb.Change_builder{AddColumn: &s4qlpb.AddColumn{}}.Build()), why: "add_column.table is empty"},
		{name: "should refuse an add column without a table name", b: changeRecord(addColumn("", "b", s4qlpb.Type_TYPE_INT, nil)), why: "add_column.table is empty"},
		{name: "should refuse an add column whose table name holds NUL", b: changeRecord(addColumn("a\x00", "b", s4qlpb.Type_TYPE_INT, nil)), why: "holds the character NUL"},
		{name: "should refuse an add column without a column", b: changeRecord(s4qlpb.Change_builder{AddColumn: s4qlpb.AddColumn_builder{Table: new("t")}.Build()}.Build()), why: "add_column has no column"},
		{name: "should refuse an add column whose column has no name", b: changeRecord(addColumn("t", "", s4qlpb.Type_TYPE_INT, nil)), why: "add_column.column.name is empty"},
		{name: "should refuse an add column whose column has no type", b: changeRecord(addColumn("t", "b", s4qlpb.Type_TYPE_UNSPECIFIED, nil)), why: "add_column.column has no type"},
		{name: "should refuse an add column whose foreign key lists columns", b: changeRecord(addedKey(foreignKey("p", noAction, []uint32{1}, "x"))), why: "add_column.foreign_keys[0] lists columns, and is of the added column"},
		{name: "should refuse an add column whose foreign key is a constraint of the table", b: changeRecord(addedKey(tableConstraint(foreignKey("p", noAction, nil, "x")))), why: "add_column.foreign_keys[0] is a constraint of the table, and is of the added column"},
		{name: "should refuse an add column whose foreign key has two parent columns", b: changeRecord(addedKey(foreignKey("p", noAction, nil, "x"), foreignKey("p", noAction, nil, "x", "y"))), why: "add_column.foreign_keys[1] has 2 parent columns for 1 columns"},
		{name: "should refuse an add column whose foreign key sets it to NULL, which it does not take", b: changeRecord(func() *s4qlpb.Change {
			c := addedKey(foreignKey("p", setNull, nil, "x"))
			c.GetAddColumn().GetColumn().ClearNullable()
			return c
		}()), why: "add_column.foreign_keys[0] sets the column to NULL, which it does not take"},
		{name: "should refuse an add column whose default is of another type", b: changeRecord(addColumn("t", "b", s4qlpb.Type_TYPE_INT, literal(text("x")))), why: "add_column.column.default"},
		{name: "should refuse an add column whose default is -0.0", b: changeRecord(addColumn("t", "b", s4qlpb.Type_TYPE_REAL, literal(realValue(math.Copysign(0, -1))))), why: "add_column.column.default"},
		{name: "should refuse an empty drop column", b: changeRecord(s4qlpb.Change_builder{DropColumn: &s4qlpb.DropColumn{}}.Build()), why: "drop_column.table is empty"},
		{name: "should refuse a drop column whose table name holds NUL", b: changeRecord(dropColumn("a\x00", 1)), why: "holds the character NUL"},
		{name: "should refuse a drop column without a position", b: changeRecord(s4qlpb.Change_builder{DropColumn: s4qlpb.DropColumn_builder{Table: new("t")}.Build()}.Build()), why: "drop_column has no column"},
		{name: "should refuse a drop column after an upserted row and a drop table", b: join(changeRecord(upsertRows("u", []uint32{0}, []*s4qlpb.Value{integer(1)})), record(2, dropTable("u")), record(2, dropColumn("t", 1))), why: "drop_column comes after a change of rows"},
		{name: "should refuse a drop column after a deleted row", b: join(changeRecord(deleteRows("t", []*s4qlpb.Value{integer(1)})), record(2, dropColumn("t", 1))), why: "drop_column comes after a change of rows"},
		{name: "should refuse an upsert rows without a table name", b: changeRecord(upsertRows("", []uint32{0}, []*s4qlpb.Value{integer(1)})), why: "upsert_rows.table is empty"},
		{name: "should refuse an upsert rows without columns", b: changeRecord(upsertRows("t", nil, []*s4qlpb.Value{})), why: "upsert_rows.columns is empty"},
		{name: "should refuse an upsert rows that lists a column twice", b: changeRecord(upsertRows("t", []uint32{0, 1, 0}, []*s4qlpb.Value{integer(1), integer(2), integer(3)})), why: "columns[2] lists column 0 twice"},
		{name: "should refuse an upsert rows without rows", b: changeRecord(s4qlpb.Change_builder{UpsertRows: s4qlpb.UpsertRows_builder{Table: new("t"), Columns: []uint32{0}}.Build()}.Build()), why: "upsert_rows has no rows"},
		{name: "should refuse a row with fewer values than columns", b: changeRecord(upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1)}, []*s4qlpb.Value{integer(1), integer(2)})), why: "has 1 values for 2 columns"},
		{name: "should refuse a row with more values than columns", b: changeRecord(upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1), integer(2)}, []*s4qlpb.Value{integer(1), integer(2), integer(3)})), why: "has 3 values for 2 columns"},
		{name: "should refuse a value without a kind in a row", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{{}})), why: "has no kind"},
		{name: "should refuse a real that is NaN in a row", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{realValue(math.NaN())})), why: "is a real that is NaN"},
		{name: "should refuse text that is not valid UTF-8 in a row", b: changeRecord(rawChange(3, join(
			protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("t")),
			protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), []byte{0}),
			protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType),
				protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType),
					protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), []byte("\xc0\x80")))),
		))), why: "record 2: string field contains invalid UTF-8"},
		{name: "should refuse a real that is infinite in a row", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{realValue(math.Inf(1))})), why: "is a real that is infinite"},
		{name: "should refuse a real that is negative and infinite in a row", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{realValue(math.Inf(-1))})), why: "is a real that is infinite"},
		{name: "should refuse a real that is -0.0 in a row", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{realValue(math.Copysign(0, -1))})), why: "is a real that is -0.0"},
		{name: "should refuse text with the character NUL in a row", b: changeRecord(upsertRows("t", []uint32{0}, []*s4qlpb.Value{text("a\x00")})), why: "is text that holds the character NUL"},
		{name: "should refuse a delete rows without a table name", b: changeRecord(deleteRows("", []*s4qlpb.Value{integer(1)})), why: "delete_rows.table is empty"},
		{name: "should refuse a delete rows without keys", b: changeRecord(deleteRows("t")), why: "delete_rows has no primary keys"},
		{name: "should refuse a primary key without values", b: changeRecord(deleteRows("t", []*s4qlpb.Value{})), why: "primary_keys[0] has no values"},
		{name: "should refuse primary keys with different numbers of values", b: changeRecord(deleteRows("t", []*s4qlpb.Value{integer(1)}, []*s4qlpb.Value{integer(1), integer(2)})), why: "has 2 values, and the first key of its batch has 1"},
		{name: "should refuse a value without a kind in a primary key", b: changeRecord(deleteRows("t", []*s4qlpb.Value{{}})), why: "has no kind"},
		{name: "should refuse a real that is NaN in a primary key", b: changeRecord(deleteRows("t", []*s4qlpb.Value{realValue(math.NaN())})), why: "is a real that is NaN"},
		{name: "should refuse a real that is infinite in a primary key", b: changeRecord(deleteRows("t", []*s4qlpb.Value{realValue(math.Inf(-1))})), why: "is a real that is infinite"},
		{name: "should refuse a real that is -0.0 in a primary key", b: changeRecord(deleteRows("t", []*s4qlpb.Value{realValue(math.Copysign(0, -1))})), why: "is a real that is -0.0"},
		{name: "should refuse text with the character NUL in a primary key", b: changeRecord(deleteRows("t", []*s4qlpb.Value{text("\x00")})), why: "is text that holds the character NUL"},
		{name: "should refuse an annotation that is not Protocol Buffers", b: join(record(1, testHeader()), protowire.AppendBytes([]byte{0x1a}, []byte{0x0a, 0x05})), why: "cannot parse invalid wire-format data"},
		{name: "should refuse SQL text that is not valid UTF-8", b: join(record(1, testHeader()), protowire.AppendBytes([]byte{0x1a},
			protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType),
				protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("\xff"))))), why: "record 2: string field contains invalid UTF-8"},
	}
	for _, test := range malformed {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := readAll(test.b, nameOf(test.b))
			is.True(t, test.why != "", "missing why: "+errorString(err))
			is.True(t, errors.Is(err, format.ErrMalformed), "error is not malformed: "+errorString(err))
			is.True(t, strings.Contains(errorString(err), test.why), "the error does not say "+test.why+": "+errorString(err))
			is.True(t, !errors.Is(err, format.ErrNewerVersion), "error is newer version")
			is.True(t, !errors.Is(err, format.ErrNameMismatch), "error is a mismatch")
		})
	}
}

// item that [format.CommitReader.Next] returned.
type item struct {
	change     *s4qlpb.Change
	annotation *s4qlpb.Annotation
}

// readAll of the commit object in b with the given name.
func readAll(b []byte, name format.Name) (*s4qlpb.Header, []item, error) {
	return readAll2(bytes.NewReader(b), name)
}

// readAll2 of the commit object from r with the given name.
func readAll2(r io.Reader, name format.Name) (*s4qlpb.Header, []item, error) {
	cr := format.NewCommitReader(r, name)
	h, err := cr.Header()
	if err != nil {
		return nil, nil, err
	}
	var items []item
	for {
		c, a, err := cr.Next()
		if errors.Is(err, io.EOF) {
			return h, items, nil
		}
		if err != nil {
			return nil, nil, err
		}
		if (c == nil) == (a == nil) {
			panic("not exactly one of change and annotation")
		}
		items = append(items, item{change: c, annotation: a})
	}
}

func FuzzCommitReader(f *testing.F) {
	for _, sample := range commitSamples() {
		b, err := os.ReadFile(filepath.Join("testdata", sample.file))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte{})
	f.Add(changeRecord(withUnknown(&s4qlpb.Change{}, 8, protowire.BytesType)))
	f.Add(changeRecord(createIndex("i", "t", ascending(0), descending(0))))
	f.Add(join(record(1, testHeader()), record(3, withUnknown(&s4qlpb.Annotation{}, 2, protowire.BytesType))))
	f.Add(changeRecord(upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1)})))
	// Defaults that are trees: one of every operator and function, one with a function and one with
	// an operator that this version does not know, an operand of a type that its operator does not
	// take, a NULL as an argument, and a tree deeper than the limit.
	f.Add(changeRecord(everyExpression()))
	f.Add(changeRecord(goqiteTable()))
	f.Add(changeRecord(withExpression(everyType(), 3, call(strftime, literal(text("%Y")), literal(text("now"))))))
	f.Add(changeRecord(withExpression(everyType(), 4, call(randomblob, literal(text("16"))))))
	f.Add(changeRecord(withExpression(everyType(), 3, call(unknownFunction, literal(text("a"))))))
	f.Add(changeRecord(withExpression(everyType(), 0, operation(unknownOperator, literal(integer(1)), literal(integer(2))))))
	f.Add(changeRecord(withExpression(everyType(), 0, operation(add, literal(integer(1)), literal(text("1"))))))
	f.Add(changeRecord(withExpression(everyType(), 3, call(hexOf, literal(null())))))
	f.Add(changeRecord(withExpression(everyType(), 0, chain(format.MaxExpressionDepth+1))))
	// The same for a column that a table gets later.
	f.Add(changeRecord(addColumn("t", "c", s4qlpb.Type_TYPE_BLOB, call(randomblob, literal(integer(16))))))
	f.Add(changeRecord(addColumn("t", "c", s4qlpb.Type_TYPE_INT, operation(add, literal(integer(1)), literal(integer(2))))))
	f.Add(changeRecord(addColumn("t", "c", s4qlpb.Type_TYPE_TEXT, call(unknownFunction, literal(text("a"))))))

	other := format.Name(sha256.Sum256([]byte("other")))

	f.Fuzz(func(t *testing.T, input []byte) {
		// With its own name, the commit object is read, or refused as newer or malformed.
		_, items, err := readAll(input, nameOf(input))
		switch {
		case err == nil:
			// What the reader accepts is one commit object message for any reader of Protocol
			// Buffers.
			var whole s4qlpb.CommitObject
			if err := proto.Unmarshal(input, &whole); err != nil {
				t.Fatalf("the reader accepts what proto.Unmarshal refuses: %v", err)
			}
			var changes int
			for _, item := range items {
				if item.change != nil {
					changes++
				}
				// A default that the reader accepts is one that is read back from its own bytes,
				// for a column of its type, as the same default.
				columns := item.change.GetCreateTable().GetColumns()
				if item.change.HasAddColumn() {
					columns = append(columns, item.change.GetAddColumn().GetColumn())
				}
				for _, column := range columns {
					if !column.HasDefault() {
						continue
					}
					b, err := format.MarshalExpression(column.GetDefault())
					if err != nil {
						t.Fatalf("the default of an accepted column is not marshalled: %v", err)
					}
					again, err := format.UnmarshalDefault(column.GetType(), b)
					if err != nil {
						t.Fatalf("the default of an accepted column is refused from its own bytes: %v", err)
					}
					if !proto.Equal(column.GetDefault(), again) {
						t.Fatalf("the default of an accepted column differs from its own bytes: %v, %v", column.GetDefault(), again)
					}
				}
			}
			if changes != len(whole.GetChanges()) {
				t.Fatalf("the reader read %v changes, and proto.Unmarshal %v", changes, len(whole.GetChanges()))
			}
		case errors.Is(err, format.ErrNameMismatch):
			t.Fatalf("mismatch with the right name: %v", err)
		case !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion):
			t.Fatalf("error is neither malformed nor newer version: %v", err)
		}

		// With another name, it is always a mismatch, whatever else is wrong with it.
		_, _, err = readAll(input, other)
		if !errors.Is(err, format.ErrNameMismatch) {
			t.Fatalf("error with the wrong name is not a mismatch: %v", err)
		}
		if errors.Is(err, format.ErrMalformed) || errors.Is(err, format.ErrNewerVersion) {
			t.Fatalf("mismatch is also another case: %v", err)
		}
	})
}

func nameOf(b []byte) format.Name {
	return format.Name(sha256.Sum256(b))
}

func join(bs ...[]byte) []byte {
	return bytes.Join(bs, nil)
}

// record of a commit object: field of [s4qlpb.CommitObject] with the message m.
func record(field protowire.Number, m proto.Message) []byte {
	b, err := proto.Marshal(m)
	if err != nil {
		panic(err)
	}
	return protowire.AppendBytes(protowire.AppendTag(nil, field, protowire.BytesType), b)
}

// changeRecord of a commit object with a valid header and the change c.
func changeRecord(c *s4qlpb.Change) []byte {
	return join(record(1, testHeader()), record(2, c))
}

// rawChange with the bytes b as the message of the given field.
func rawChange(field protowire.Number, b []byte) *s4qlpb.Change {
	c := &s4qlpb.Change{}
	c.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, field, protowire.BytesType), b))
	return c
}

// withUnknown field in m, with a value of the given wire type, and return m.
func withUnknown[M proto.Message](m M, field protowire.Number, typ protowire.Type) M {
	var b []byte
	switch typ {
	case protowire.VarintType:
		b = protowire.AppendVarint(protowire.AppendTag(nil, field, typ), 1)
	case protowire.Fixed64Type:
		b = protowire.AppendFixed64(protowire.AppendTag(nil, field, typ), 1)
	case protowire.BytesType:
		b = protowire.AppendBytes(protowire.AppendTag(nil, field, typ), []byte{0x08, 0x01})
	}
	r := m.ProtoReflect()
	r.SetUnknown(append(r.GetUnknown(), b...))
	return m
}

// withRandom is h with the given random value, which is set also when it is empty.
func withRandom(h *s4qlpb.Header, random []byte) *s4qlpb.Header {
	h.SetRandom(random)
	return h
}

func testHeader() *s4qlpb.Header {
	return header(0, format.EmptyLog[:], time.Date(2026, 11, 12, 12, 0, 0, 123_456_789, time.UTC))
}

// header with the given version, parent, and commit time, and the random value [testRandom].
func header(version uint32, parent []byte, commitTime time.Time) *s4qlpb.Header {
	return s4qlpb.Header_builder{Version: &version, Parent: parent, CommitTime: timestamppb.New(commitTime), Random: testRandom[:]}.Build()
}

func createTable(table string, columns []string, primaryKey []uint32) *s4qlpb.Change {
	types := make([]s4qlpb.Type, len(columns))
	for i := range types {
		types[i] = s4qlpb.Type_TYPE_INT
	}
	return createTypedTable(table, columns, types, primaryKey)
}

// createTypedTable with the columns of the given names and types.
func createTypedTable(table string, columns []string, types []s4qlpb.Type, primaryKey []uint32) *s4qlpb.Change {
	var cs []*s4qlpb.Column
	for i, name := range columns {
		cs = append(cs, s4qlpb.Column_builder{Name: &name, Type: new(types[i])}.Build())
	}
	return s4qlpb.Change_builder{CreateTable: s4qlpb.CreateTable_builder{Table: &table, Columns: cs, PrimaryKey: primaryKey}.Build()}.Build()
}

// unique gives the create table c the constraints of uniqueness of the columns of sets, of which the
// first before come before the primary key, and returns c.
func unique(c *s4qlpb.Change, before int, sets ...[]uint32) *s4qlpb.Change {
	var constraints []*s4qlpb.UniqueConstraint
	for _, columns := range sets {
		constraints = append(constraints, s4qlpb.UniqueConstraint_builder{Columns: columns}.Build())
	}
	c.GetCreateTable().SetUnique(constraints)
	if before > 0 {
		c.GetCreateTable().SetUniqueBeforePrimaryKey(uint32(before))
	}
	return c
}

// The actions of a foreign key.
const (
	noAction = s4qlpb.DeleteAction_DELETE_ACTION_NO_ACTION
	cascade  = s4qlpb.DeleteAction_DELETE_ACTION_CASCADE
	setNull  = s4qlpb.DeleteAction_DELETE_ACTION_SET_NULL

	updateCascade = s4qlpb.UpdateAction_UPDATE_ACTION_CASCADE
)

// foreignKey of the columns at the given positions, which references the parent columns of the table
// parent.
func foreignKey(parent string, action s4qlpb.DeleteAction, columns []uint32, parentColumns ...string) *s4qlpb.ForeignKey {
	k := s4qlpb.ForeignKey_builder{Columns: columns, Parent: &parent, ParentColumns: parentColumns, OnDelete: &action}.Build()
	if len(columns) > 1 {
		return tableConstraint(k)
	}
	return k
}

// tableConstraint makes the foreign key k one that was written after the columns, and returns k.
func tableConstraint(k *s4qlpb.ForeignKey) *s4qlpb.ForeignKey {
	k.SetTableConstraint(true)
	return k
}

// onUpdate gives the foreign key k the action for an update, and returns k.
func onUpdate(k *s4qlpb.ForeignKey, action s4qlpb.UpdateAction) *s4qlpb.ForeignKey {
	k.SetOnUpdate(action)
	return k
}

// updating is the create table of a table with two foreign keys whose action for an update is a cascade, one
// of them of two columns and to the table itself, and one key without it.
func updating() *s4qlpb.Change {
	return foreignKeys(nullable(createTable("child", []string{"org", "id", "up"}, []uint32{0, 1}), 2),
		onUpdate(foreignKey("orgs", cascade, []uint32{0}, "id"), updateCascade), onUpdate(foreignKey("child", noAction, []uint32{0, 2}, "org", "id"), updateCascade), foreignKey("n", noAction, []uint32{1}, "id"))
}

// foreignKeys gives the create table c the foreign keys, and returns c.
func foreignKeys(c *s4qlpb.Change, keys ...*s4qlpb.ForeignKey) *s4qlpb.Change {
	c.GetCreateTable().SetForeignKeys(keys)
	return c
}

// addedKey is an add column with the foreign keys.
func addedKey(keys ...*s4qlpb.ForeignKey) *s4qlpb.Change {
	c := addColumn("t", "b", s4qlpb.Type_TYPE_INT, nil)
	c.GetAddColumn().SetForeignKeys(keys)
	return c
}

// twoColumns is the create table of a table t of the columns a, its key, and b.
func twoColumns() *s4qlpb.Change { return createTable("t", []string{"a", "b"}, []uint32{0}) }

// children is the create table of a table with a foreign key of each action, one of them of two columns
// and to the table itself.
func children() *s4qlpb.Change {
	return foreignKeys(nullable(createTable("child", []string{"org", "id", "up", "user"}, []uint32{0, 1}), 2, 3),
		foreignKey("users", setNull, []uint32{3}, "email"), foreignKey("child", noAction, []uint32{2, 0}, "id", "org"), tableConstraint(foreignKey("n", cascade, []uint32{0}, "id")))
}

// uniqueIndex makes the create index c one of a unique index, and returns c.
func uniqueIndex(c *s4qlpb.Change) *s4qlpb.Change {
	c.GetCreateIndex().SetUnique(true)
	return c
}

// nullable makes the columns at the given positions of the create table c take NULL, and returns c.
func nullable(c *s4qlpb.Change, positions ...int) *s4qlpb.Change {
	for _, position := range positions {
		c.GetCreateTable().GetColumns()[position].SetNullable(true)
	}
	return c
}

// withDefault gives the column at position of the create table c the default of the literal v
// alone, and returns c.
func withDefault(c *s4qlpb.Change, position int, v *s4qlpb.Value) *s4qlpb.Change {
	return withExpression(c, position, literal(v))
}

// withExpression gives the column at position of the create table c the default e, and returns c.
func withExpression(c *s4qlpb.Change, position int, e *s4qlpb.Expression) *s4qlpb.Change {
	c.GetCreateTable().GetColumns()[position].SetDefault(e)
	return c
}

// unknownOperator and unknownFunction are the first numbers after the values of their enumerations,
// which a newer version of the format would use.
var (
	unknownOperator = s4qlpb.Operator(len(s4qlpb.Operator_name))
	unknownFunction = s4qlpb.Function(len(s4qlpb.Function_name))
)

// literal is the expression of the value v.
func literal(v *s4qlpb.Value) *s4qlpb.Expression {
	return s4qlpb.Expression_builder{Literal: v}.Build()
}

// operation is the expression of the operator applied to the operands.
func operation(operator s4qlpb.Operator, operands ...*s4qlpb.Expression) *s4qlpb.Expression {
	return s4qlpb.Expression_builder{Operation: s4qlpb.Operation_builder{Operator: &operator, Operands: operands}.Build()}.Build()
}

// call is the expression of the function called with the arguments.
func call(function s4qlpb.Function, arguments ...*s4qlpb.Expression) *s4qlpb.Expression {
	return s4qlpb.Expression_builder{Call: s4qlpb.Call_builder{Function: &function, Arguments: arguments}.Build()}.Build()
}

// The operators and the functions of an expression, by short names.
const (
	negate      = s4qlpb.Operator_OPERATOR_NEGATE
	add         = s4qlpb.Operator_OPERATOR_ADD
	subtract    = s4qlpb.Operator_OPERATOR_SUBTRACT
	multiply    = s4qlpb.Operator_OPERATOR_MULTIPLY
	divide      = s4qlpb.Operator_OPERATOR_DIVIDE
	concatenate = s4qlpb.Operator_OPERATOR_CONCATENATE
	lower       = s4qlpb.Function_FUNCTION_LOWER
	hexOf       = s4qlpb.Function_FUNCTION_HEX
	strftime    = s4qlpb.Function_FUNCTION_STRFTIME
	randomblob  = s4qlpb.Function_FUNCTION_RANDOMBLOB

	equal          = s4qlpb.Operator_OPERATOR_EQUAL
	notEqual       = s4qlpb.Operator_OPERATOR_NOT_EQUAL
	less           = s4qlpb.Operator_OPERATOR_LESS
	lessOrEqual    = s4qlpb.Operator_OPERATOR_LESS_OR_EQUAL
	greater        = s4qlpb.Operator_OPERATOR_GREATER
	greaterOrEqual = s4qlpb.Operator_OPERATOR_GREATER_OR_EQUAL
	isNull         = s4qlpb.Operator_OPERATOR_IS_NULL
	isNotNull      = s4qlpb.Operator_OPERATOR_IS_NOT_NULL
	in             = s4qlpb.Operator_OPERATOR_IN
	notIn          = s4qlpb.Operator_OPERATOR_NOT_IN
	and            = s4qlpb.Operator_OPERATOR_AND
	caseWhen       = s4qlpb.Operator_OPERATOR_CASE
	caseOf         = s4qlpb.Operator_OPERATOR_CASE_OF
	coalesce       = s4qlpb.Function_FUNCTION_COALESCE
	ifnull         = s4qlpb.Function_FUNCTION_IFNULL
	nullif         = s4qlpb.Function_FUNCTION_NULLIF
	iif            = s4qlpb.Function_FUNCTION_IIF
	ifThen         = s4qlpb.Function_FUNCTION_IF
)

// chain is a tree of the given depth, from 1: the integer 1 alone, or the sum of a chain one less
// deep and 1, so that it has 2*depth-1 nodes.
func chain(depth int) *s4qlpb.Expression {
	e := literal(integer(1))
	for range depth - 1 {
		e = operation(add, e, literal(integer(1)))
	}
	return e
}

// wide is a tree of the given number of nodes, which is odd, and at most as deep as it takes: a
// balanced tree of sums of the integer 1.
func wide(nodes int) *s4qlpb.Expression {
	if nodes == 1 {
		return literal(integer(1))
	}
	left := (nodes - 1) / 2
	if left%2 == 0 {
		left++
	}
	return operation(add, wide(left), wide(nodes-1-left))
}

// goqiteID is the tree of `'m_' || lower(hex(x'00ff'))`, the default of the id of goqite's table
// with a blob literal in place of its random bytes.
func goqiteID() *s4qlpb.Expression {
	return operation(concatenate, literal(text("m_")), call(lower, call(hexOf, literal(blob([]byte{0x00, 0xff})))))
}

func dropTable(table string) *s4qlpb.Change {
	return s4qlpb.Change_builder{DropTable: s4qlpb.DropTable_builder{Table: &table}.Build()}.Build()
}

// createIndex with the given name on the table, of the given columns.
func createIndex(index, table string, columns ...*s4qlpb.IndexColumn) *s4qlpb.Change {
	return s4qlpb.Change_builder{CreateIndex: s4qlpb.CreateIndex_builder{Index: &index, Table: &table, Columns: columns}.Build()}.Build()
}

// ascending is a column of an index in ascending order, as a commit object holds it: without the
// field for the direction.
func ascending(column uint32) *s4qlpb.IndexColumn {
	return s4qlpb.IndexColumn_builder{Column: &column}.Build()
}

// descending is a column of an index in descending order.
func descending(column uint32) *s4qlpb.IndexColumn {
	return s4qlpb.IndexColumn_builder{Column: &column, Descending: new(true)}.Build()
}

func dropIndex(index string) *s4qlpb.Change {
	return s4qlpb.Change_builder{DropIndex: s4qlpb.DropIndex_builder{Index: &index}.Build()}.Build()
}

// addColumn of the name and the type to the table, which takes NULL and has the default dflt, or
// none if it is nil.
func addColumn(table, name string, typ s4qlpb.Type, dflt *s4qlpb.Expression) *s4qlpb.Change {
	c := s4qlpb.Column_builder{Name: &name, Type: &typ, Nullable: new(true), Default: dflt}.Build()
	return s4qlpb.Change_builder{AddColumn: s4qlpb.AddColumn_builder{Table: &table, Column: c}.Build()}.Build()
}

func dropColumn(table string, column uint32) *s4qlpb.Change {
	return s4qlpb.Change_builder{DropColumn: s4qlpb.DropColumn_builder{Table: &table, Column: &column}.Build()}.Build()
}

func renameColumn(table string, column uint32, name string) *s4qlpb.Change {
	return s4qlpb.Change_builder{RenameColumn: s4qlpb.RenameColumn_builder{Table: &table, Column: &column, Name: &name}.Build()}.Build()
}

func renameTable(table, name string) *s4qlpb.Change {
	return s4qlpb.Change_builder{RenameTable: s4qlpb.RenameTable_builder{Table: &table, Name: &name}.Build()}.Build()
}

func upsertRows(table string, columns []uint32, rows ...[]*s4qlpb.Value) *s4qlpb.Change {
	var rs []*s4qlpb.Row
	for _, values := range rows {
		rs = append(rs, s4qlpb.Row_builder{Values: values}.Build())
	}
	return s4qlpb.Change_builder{UpsertRows: s4qlpb.UpsertRows_builder{Table: &table, Columns: columns, Rows: rs}.Build()}.Build()
}

func deleteRows(table string, keys ...[]*s4qlpb.Value) *s4qlpb.Change {
	var ks []*s4qlpb.PrimaryKey
	for _, values := range keys {
		ks = append(ks, s4qlpb.PrimaryKey_builder{Values: values}.Build())
	}
	return s4qlpb.Change_builder{DeleteRows: s4qlpb.DeleteRows_builder{Table: &table, PrimaryKeys: ks}.Build()}.Build()
}

func statement(sql string) *s4qlpb.Annotation {
	return s4qlpb.Annotation_builder{Statement: s4qlpb.Statement_builder{Sql: &sql}.Build()}.Build()
}

// oldStatement is a statement of the shape that version 0 had before its field 2, the parameters,
// was taken out of the format: the text sql, and the values of parameters in field 2, which this
// version does not know.
func oldStatement(sql string, parameters ...*s4qlpb.Value) *s4qlpb.Annotation {
	a := statement(sql)
	s := a.GetStatement().ProtoReflect()
	b := s.GetUnknown()
	for _, p := range parameters {
		v, err := proto.Marshal(p)
		if err != nil {
			panic(err)
		}
		b = protowire.AppendBytes(protowire.AppendTag(b, 2, protowire.BytesType), v)
	}
	s.SetUnknown(b)
	return a
}

func integer(i int64) *s4qlpb.Value {
	return s4qlpb.Value_builder{Integer: &i}.Build()
}

func realValue(f float64) *s4qlpb.Value {
	return s4qlpb.Value_builder{Real: &f}.Build()
}

func text(s string) *s4qlpb.Value {
	return s4qlpb.Value_builder{Text: &s}.Build()
}

func blob(b []byte) *s4qlpb.Value {
	if b == nil {
		b = []byte{}
	}
	return s4qlpb.Value_builder{Blob: b}.Build()
}

func null() *s4qlpb.Value {
	return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
}

// errorReader fails every read with err, or only the first if once is set, and then ends.
type errorReader struct {
	err    error
	once   bool
	failed bool
}

func (r *errorReader) Read([]byte) (int, error) {
	if r.once && r.failed {
		return 0, io.EOF
	}
	r.failed = true
	return 0, r.err
}

// chunk is one Read result of a [chunkReader].
type chunk struct {
	b   []byte
	err error
}

// chunkReader delivers its chunks one Read at a time, returning each chunk's error with its last
// byte, and then returns [io.EOF] on all later reads.
type chunkReader struct {
	chunks []chunk
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if len(r.chunks) == 0 {
		return 0, io.EOF
	}
	c := &r.chunks[0]
	n := copy(p, c.b)
	c.b = c.b[n:]
	if len(c.b) == 0 {
		err := c.err
		r.chunks = r.chunks[1:]
		return n, err
	}
	return n, nil
}

// exactChangeRecord with a payload of exactly size bytes, returning its tag and length prefix
// separately from its payload.
func exactChangeRecord(t *testing.T, build func(padding string) *s4qlpb.Change, size int) (prefix, payload []byte) {
	t.Helper()
	base, err := proto.Marshal(build(strings.Repeat("x", size)))
	is.NotError(t, err)
	padLen := size - (len(base) - size)
	payload, err = proto.Marshal(build(strings.Repeat("x", padLen)))
	is.NotError(t, err)
	is.Equal(t, size, len(payload))
	prefix = protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.BytesType), uint64(len(payload)))
	return prefix, payload
}

// commitSample is a commit object of version 0 that is committed as a file in testdata.
type commitSample struct {
	file       string
	parent     format.Name
	commitTime time.Time
	random     format.Random
	// write the changes and annotations of the sample.
	write func(w *format.CommitWriter) error
	// want is what the reader reads from the sample, after its header.
	want []item
}

func commitSamples() []commitSample {
	return []commitSample{
		{
			file:       "commit-v0-first.bin",
			parent:     format.EmptyLog,
			commitTime: time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC),
			random:     format.Random{0x5f, 0x0e, 0x2c, 0x91, 0x73, 0xd8, 0x46, 0xab, 0x10, 0xc4, 0x9e, 0x37, 0x62, 0xf5, 0x08, 0xbd},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.CreateTable(nullable(createTable("users", []string{"id", "age"}, []uint32{0}), 1).GetCreateTable()),
					w.UpsertRow("users", []uint32{0, 1}, []*s4qlpb.Value{integer(1), integer(42)}),
					w.UpsertRow("users", []uint32{0, 1}, []*s4qlpb.Value{integer(2), null()}),
					w.CreateIndex(createIndex("users_age", "users", ascending(1)).GetCreateIndex()),
					w.Annotate(statement("create table users (id int primary key, age int) strict")),
					w.Annotate(statement("insert into users values (?, ?), (?, ?)")),
				)
			},
			want: []item{
				{change: nullable(createTable("users", []string{"id", "age"}, []uint32{0}), 1)},
				{change: upsertRows("users", []uint32{0, 1}, []*s4qlpb.Value{integer(1), integer(42)}, []*s4qlpb.Value{integer(2), null()})},
				{change: createIndex("users_age", "users", ascending(1))},
				{annotation: statement("create table users (id int primary key, age int) strict")},
				{annotation: statement("insert into users values (?, ?), (?, ?)")},
			},
		},
		{
			file:       "commit-v0-all.bin",
			parent:     format.Name(sha256.Sum256([]byte("commit-v0-first.bin"))),
			commitTime: time.Date(2026, 11, 12, 9, 31, 2, 123_456_789, time.UTC),
			random:     format.Random{0xe1, 0x3a, 0x77, 0x04, 0xc9, 0x5b, 0x28, 0xf0, 0x96, 0x6d, 0x01, 0xb2, 0x4f, 0x8c, 0xd3, 0x1e},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.DropIndex("users_age"),
					w.AddColumn(addColumn("users", "name", s4qlpb.Type_TYPE_TEXT, literal(text("it's"))).GetAddColumn()),
					w.CreateTable(withDefault(nullable(createTable("kv", []string{"a", "b", "c"}, []uint32{1, 0}), 2), 2, null()).GetCreateTable()),
					w.UpsertRow("kv", []uint32{0, 1, 2}, []*s4qlpb.Value{integer(-7), text("ü"), realValue(2.5)}),
					w.UpsertRow("kv", []uint32{0, 1, 2}, []*s4qlpb.Value{integer(8), text(""), blob([]byte{0, 0xff})}),
					w.UpsertRow("kv", []uint32{1, 0, 2}, []*s4qlpb.Value{text("x"), integer(9), null()}),
					w.UpsertRow("kv", []uint32{0, 1}, []*s4qlpb.Value{integer(-7), text("ü")}),
					w.DeleteRow("kv", []*s4qlpb.Value{text("x"), integer(9)}),
					w.DeleteRow("kv", []*s4qlpb.Value{text(""), integer(8)}),
					w.DropTable("users"),
					w.CreateTable(everyDefault().GetCreateTable()),
					w.CreateTable(everyExpression().GetCreateTable()),
					w.CreateTable(goqiteTable().GetCreateTable()),
					w.CreateTable(timesTable().GetCreateTable()),
					w.CreateTable(everyChoice().GetCreateTable()),
					w.CreateTable(everyFunction().GetCreateTable()),
					w.UpsertRow("every", []uint32{0, 1, 2, 3, 4}, []*s4qlpb.Value{integer(math.MinInt64), integer(math.MaxInt64), realValue(-math.MaxFloat64), text("é😀"), blob([]byte{})}),
					w.UpsertRow("every", []uint32{0, 1, 2, 3, 4}, []*s4qlpb.Value{integer(0), integer(-1), realValue(0), text(""), blob([]byte{0})}),
					w.DeleteRow("every", []*s4qlpb.Value{integer(1)}),
					w.CreateIndex(createIndex("kv_c_a", "kv", descending(2), ascending(0)).GetCreateIndex()),
					w.Annotate(statement("update kv set c = ? where a = ?")),
					w.Annotate(statement("select ?, ?, ?, ?, ?")),
					w.Annotate(statement("insert into every (c) values (?)")),
				)
			},
			want: []item{
				{change: dropIndex("users_age")},
				{change: addColumn("users", "name", s4qlpb.Type_TYPE_TEXT, literal(text("it's")))},
				{change: withDefault(nullable(createTable("kv", []string{"a", "b", "c"}, []uint32{1, 0}), 2), 2, null())},
				{change: upsertRows("kv", []uint32{0, 1, 2},
					[]*s4qlpb.Value{integer(-7), text("ü"), realValue(2.5)},
					[]*s4qlpb.Value{integer(8), text(""), blob([]byte{0, 0xff})})},
				{change: upsertRows("kv", []uint32{1, 0, 2}, []*s4qlpb.Value{text("x"), integer(9), null()})},
				{change: upsertRows("kv", []uint32{0, 1}, []*s4qlpb.Value{integer(-7), text("ü")})},
				{change: deleteRows("kv", []*s4qlpb.Value{text("x"), integer(9)}, []*s4qlpb.Value{text(""), integer(8)})},
				{change: dropTable("users")},
				{change: everyDefault()},
				{change: everyExpression()},
				{change: goqiteTable()},
				{change: timesTable()},
				{change: everyChoice()},
				{change: everyFunction()},
				{change: upsertRows("every", []uint32{0, 1, 2, 3, 4},
					[]*s4qlpb.Value{integer(math.MinInt64), integer(math.MaxInt64), realValue(-math.MaxFloat64), text("é😀"), blob([]byte{})},
					[]*s4qlpb.Value{integer(0), integer(-1), realValue(0), text(""), blob([]byte{0})})},
				{change: deleteRows("every", []*s4qlpb.Value{integer(1)})},
				{change: createIndex("kv_c_a", "kv", descending(2), ascending(0))},
				{annotation: statement("update kv set c = ? where a = ?")},
				{annotation: statement("select ?, ?, ?, ?, ?")},
				{annotation: statement("insert into every (c) values (?)")},
			},
		},
		{
			file:       "commit-v0-unique.bin",
			parent:     format.Name(sha256.Sum256([]byte("commit-v0-all.bin"))),
			commitTime: time.Date(2026, 12, 24, 9, 32, 0, 0, time.UTC),
			random:     format.Random{0x21, 0xc7, 0x0b, 0x94, 0x5e, 0xf8, 0x36, 0x6a, 0xd1, 0x02, 0xbd, 0x47, 0x8e, 0x19, 0xa3, 0x70},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.CreateTable(uniqueTable().GetCreateTable()),
					w.CreateTable(uniqueInteger().GetCreateTable()),
					w.DeleteRow("kv", []*s4qlpb.Value{text("ü"), integer(-7)}),
					w.UpsertRow("kv", []uint32{0, 1, 2}, []*s4qlpb.Value{integer(8), text("ü"), realValue(2.5)}),
					w.CreateIndex(uniqueIndex(createIndex("kv_c", "kv", descending(2))).GetCreateIndex()),
					w.Annotate(statement("create unique index kv_c on kv (c desc)")),
				)
			},
			want: []item{
				{change: uniqueTable()},
				{change: uniqueInteger()},
				{change: deleteRows("kv", []*s4qlpb.Value{text("ü"), integer(-7)})},
				{change: upsertRows("kv", []uint32{0, 1, 2}, []*s4qlpb.Value{integer(8), text("ü"), realValue(2.5)})},
				{change: uniqueIndex(createIndex("kv_c", "kv", descending(2)))},
				{annotation: statement("create unique index kv_c on kv (c desc)")},
			},
		},
		{
			file:       "commit-v0-foreign-keys.bin",
			parent:     format.Name(sha256.Sum256([]byte("commit-v0-unique.bin"))),
			commitTime: time.Date(2026, 12, 25, 10, 5, 0, 0, time.UTC),
			random:     format.Random{0x90, 0x3a, 0x51, 0xee, 0x07, 0xb8, 0x6c, 0xd2, 0x44, 0x1f, 0xa9, 0x65, 0x3b, 0xc0, 0x88, 0x1d},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.CreateTable(children().GetCreateTable()),
					w.AddColumn(addedKey(foreignKey("users", cascade, nil, "email"), foreignKey("t", setNull, nil, "id")).GetAddColumn()),
					w.Annotate(statement("alter table t add column b int references users (email) on delete cascade references t (id) on delete set null")),
				)
			},
			want: []item{
				{change: children()},
				{change: addedKey(foreignKey("users", cascade, nil, "email"), foreignKey("t", setNull, nil, "id"))},
				{annotation: statement("alter table t add column b int references users (email) on delete cascade references t (id) on delete set null")},
			},
		},
		{
			file:       "commit-v0-drop-column.bin",
			parent:     format.Name(sha256.Sum256([]byte("commit-v0-foreign-keys.bin"))),
			commitTime: time.Date(2026, 12, 25, 18, 30, 0, 0, time.UTC),
			random:     format.Random{0x4b, 0x0c, 0xf2, 0x19, 0xd7, 0x63, 0x8a, 0x35, 0xe0, 0x5e, 0x71, 0x9b, 0x26, 0xad, 0x0f, 0xc4},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.DropColumn("t", 1),
					w.AddColumn(addColumn("t", "b", s4qlpb.Type_TYPE_TEXT, literal(text("new"))).GetAddColumn()),
					w.DropColumn("users", 0),
					w.DeleteRow("t", []*s4qlpb.Value{integer(1)}),
					w.UpsertRow("t", []uint32{0, 1}, []*s4qlpb.Value{integer(2), text("two")}),
					w.Annotate(statement("alter table t drop column b")),
				)
			},
			want: []item{
				{change: dropColumn("t", 1)},
				{change: addColumn("t", "b", s4qlpb.Type_TYPE_TEXT, literal(text("new")))},
				{change: dropColumn("users", 0)},
				{change: deleteRows("t", []*s4qlpb.Value{integer(1)})},
				{change: upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(2), text("two")})},
				{annotation: statement("alter table t drop column b")},
			},
		},
		{
			file:       "commit-v0-renames.bin",
			parent:     format.Name(sha256.Sum256([]byte("commit-v0-foreign-keys.bin"))),
			commitTime: time.Date(2026, 12, 25, 21, 40, 0, 0, time.UTC),
			random:     format.Random{0x5c, 0x02, 0xf7, 0x88, 0x3e, 0xd9, 0x11, 0xa6, 0x70, 0xcb, 0x4f, 0x95, 0x2d, 0xe8, 0x06, 0xb3},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.RenameTable(renameTable("t", "t \"old\"").GetRenameTable()),
					w.CreateTable(createTable("t", []string{"id"}, []uint32{0}).GetCreateTable()),
					w.RenameColumn(renameColumn("users", 2, "é").GetRenameColumn()),
					w.RenameColumn(renameColumn("users", 0, "email").GetRenameColumn()),
					w.UpsertRow("t", []uint32{0}, []*s4qlpb.Value{integer(1)}),
					w.Annotate(statement("alter table t rename to \"t \"\"old\"\"\"")),
				)
			},
			want: []item{
				{change: renameTable("t", "t \"old\"")},
				{change: createTable("t", []string{"id"}, []uint32{0})},
				{change: renameColumn("users", 2, "é")},
				{change: renameColumn("users", 0, "email")},
				{change: upsertRows("t", []uint32{0}, []*s4qlpb.Value{integer(1)})},
				{annotation: statement("alter table t rename to \"t \"\"old\"\"\"")},
			},
		},
		{
			file:       "commit-v0-on-update.bin",
			parent:     format.Name(sha256.Sum256([]byte("commit-v0-foreign-keys.bin"))),
			commitTime: time.Date(2026, 12, 25, 18, 5, 0, 0, time.UTC),
			random:     format.Random{0x1c, 0x77, 0xd0, 0x4e, 0x92, 0x05, 0xeb, 0x3f, 0xa8, 0x61, 0x2d, 0xf4, 0x59, 0x86, 0x13, 0xbe},
			write: func(w *format.CommitWriter) error {
				return errors.Join(
					w.CreateTable(updating().GetCreateTable()),
					w.AddColumn(addedKey(onUpdate(foreignKey("users", noAction, nil, "id"), updateCascade)).GetAddColumn()),
					w.Annotate(statement("alter table t add column b int references users (id) on update cascade")),
				)
			},
			want: []item{
				{change: updating()},
				{change: addedKey(onUpdate(foreignKey("users", noAction, nil, "id"), updateCascade))},
				{annotation: statement("alter table t add column b int references users (id) on update cascade")},
			},
		},
	}
}

// uniqueTable is the create table of a table with constraints of uniqueness on both sides of its
// primary key, of one column and of two, one of them of the columns of the key in another order.
func uniqueTable() *s4qlpb.Change {
	return unique(nullable(createTable("users", []string{"org", "id", "email"}, []uint32{0, 1}), 2), 1, []uint32{2}, []uint32{1, 0}, []uint32{0, 2})
}

// uniqueInteger is the create table of a table whose primary key is one INTEGER column, which comes
// after every constraint of uniqueness.
func uniqueInteger() *s4qlpb.Change {
	return unique(createTypedTable("n", []string{"id", "u"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_TEXT}, []uint32{0}), 1, []uint32{1})
}

// everyDefault is [everyType] with a default for each column but the last, of its type, and one
// of NULL for the last, which does not take NULL.
func everyDefault() *s4qlpb.Change {
	return withDefault(withDefault(withDefault(withDefault(withDefault(everyType(), 0, integer(-1)), 1, integer(0)), 2, realValue(0.5)), 3, text("it's")), 4, null())
}

// everyExpression is the create table of a table whose defaults are trees that hold, together, every
// kind of node, and every operator and function that computes a number or text: goqite's id on its key, arithmetic of
// integers, arithmetic with a real and an operand that is -0.0, and a concatenation of a call.
func everyExpression() *s4qlpb.Change {
	c := createTypedTable("computed", []string{"id", "n", "r", "s"},
		[]s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT}, []uint32{0})
	withExpression(c, 0, goqiteID())
	withExpression(c, 1, operation(add, operation(negate, literal(integer(1))), operation(multiply, literal(integer(2)), operation(subtract, literal(integer(7)), literal(integer(4))))))
	withExpression(c, 2, operation(divide, operation(add, literal(realValue(math.Copysign(0, -1))), literal(integer(3))), literal(realValue(2))))
	return nullable(withExpression(c, 3, operation(concatenate, call(hexOf, literal(text("é"))), literal(text("")))), 3)
}

// everyChoice is the create table of a table whose defaults hold each operator and function that chooses
// one of its operands, and each operator of a condition, with NULL where one may stand.
func everyChoice() *s4qlpb.Change {
	one, two, a := literal(integer(1)), literal(integer(2)), literal(text("a"))
	c := createTypedTable("chosen", []string{"id", "n", "r", "s"},
		[]s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT}, []uint32{0})
	withExpression(c, 0, call(coalesce, literal(null()), call(ifnull, literal(null()), a), a))
	withExpression(c, 1, operation(caseWhen,
		operation(and, operation(equal, one, two), operation(notEqual, a, literal(null())), operation(isNull, call(nullif, one, two))), one,
		operation(and, operation(less, one, two), operation(lessOrEqual, one, two), operation(isNotNull, a)), two,
		operation(add, one, two)))
	withExpression(c, 2, operation(caseOf, a, a, literal(realValue(1.5)), literal(text("b")), literal(null())))
	return withExpression(c, 3, call(iif, operation(greater, one, two), a, operation(greaterOrEqual, one, two), a,
		call(ifThen, operation(in, one, one, two), a, operation(notIn, one, two), literal(null()))))
}

// everyFunction is the create table of a table whose defaults hold each function that computes its value from
// all of its arguments, with each number of arguments that it takes, and min and max.
func everyFunction() *s4qlpb.Change {
	one, half, a, b, nothing := literal(integer(1)), literal(realValue(0.5)), literal(text("a")), literal(blob([]byte("a"))), literal(null())
	c := createTypedTable("functions", []string{"id", "n", "r", "s", "b"},
		[]s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB}, []uint32{0})
	withExpression(c, 0, call(s4qlpb.Function_FUNCTION_UPPER, call(s4qlpb.Function_FUNCTION_SUBSTR,
		call(s4qlpb.Function_FUNCTION_REPLACE, a, a, call(s4qlpb.Function_FUNCTION_CHAR, one, one, one)), one)))
	withExpression(c, 1, operation(add, call(s4qlpb.Function_FUNCTION_LENGTH, b), operation(add, call(s4qlpb.Function_FUNCTION_OCTET_LENGTH, a),
		operation(add, call(s4qlpb.Function_FUNCTION_INSTR, b, b), operation(add, call(s4qlpb.Function_FUNCTION_UNICODE, a),
			call(s4qlpb.Function_FUNCTION_ABS, call(s4qlpb.Function_FUNCTION_CAST_INTEGER, nothing)))))))
	withExpression(c, 2, call(s4qlpb.Function_FUNCTION_MIN, call(s4qlpb.Function_FUNCTION_ROUND, half), call(s4qlpb.Function_FUNCTION_ROUND, one, one), call(s4qlpb.Function_FUNCTION_CAST_REAL, a)))
	withExpression(c, 3, call(s4qlpb.Function_FUNCTION_MAX, call(s4qlpb.Function_FUNCTION_TRIM, a), call(s4qlpb.Function_FUNCTION_LTRIM, a, a), call(s4qlpb.Function_FUNCTION_RTRIM, a, a),
		call(s4qlpb.Function_FUNCTION_TYPEOF, nothing), call(s4qlpb.Function_FUNCTION_CAST_TEXT, half)))
	return withExpression(c, 4, call(s4qlpb.Function_FUNCTION_SUBSTRING, call(s4qlpb.Function_FUNCTION_CAST_BLOB, one), one, one))
}

// goqiteTable is the create table of goqite's table with its defaults, as trees: the id of
// `'m_' || lower(hex(randomblob(16)))`, and the timestamps of `strftime('%Y-%m-%dT%H:%M:%fZ')`, the
// second with a format of strftime, on a column that takes NULL, and a blob of `randomblob(1 + 15)`.
func goqiteTable() *s4qlpb.Change {
	c := createTypedTable("goqite", []string{"id", "created", "updated", "body"},
		[]s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB}, []uint32{0})
	withExpression(c, 0, operation(concatenate, literal(text("m_")), call(lower, call(hexOf, call(randomblob, literal(integer(16)))))))
	withExpression(c, 1, call(strftime, literal(text("%Y-%m-%dT%H:%M:%fZ"))))
	withExpression(c, 2, call(strftime, operation(concatenate, literal(text("%Y-%m-%dT")), call(strftime, literal(text("%H:%M:%fZ"))))))
	withExpression(c, 3, call(randomblob, operation(add, literal(integer(1)), literal(integer(15)))))
	return nullable(c, 2)
}

// timesTable is the create table of a table whose defaults are the functions of the current time:
// `date()`, `time()`, `datetime()`, `unixepoch() - 86400`, and `julianday()`.
func timesTable() *s4qlpb.Change {
	c := createTypedTable("times", []string{"day", "clock", "at", "yesterday", "julian"},
		[]s4qlpb.Type{s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL}, []uint32{0})
	withExpression(c, 0, call(s4qlpb.Function_FUNCTION_DATE))
	withExpression(c, 1, call(s4qlpb.Function_FUNCTION_TIME))
	withExpression(c, 2, call(s4qlpb.Function_FUNCTION_DATETIME))
	withExpression(c, 3, operation(subtract, call(s4qlpb.Function_FUNCTION_UNIXEPOCH), literal(integer(86400))))
	return withExpression(c, 4, call(s4qlpb.Function_FUNCTION_JULIANDAY))
}

// everyType is the create table of a table with a column of every type.
func everyType() *s4qlpb.Change {
	return createTypedTable("every", []string{"a", "b", "c", "d", "e"},
		[]s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB}, []uint32{0})
}

// TestCommitSamples reads the sample commit objects in testdata, and checks that they are what the
// current code writes, since the format is a draft. Run it with -update to write them again.
func TestCommitSamples(t *testing.T) {
	for _, sample := range commitSamples() {
		t.Run("should read "+sample.file+" as written, and write it the same", func(t *testing.T) {
			var b bytes.Buffer
			w, err := format.NewCommitWriter(&b, sample.parent, sample.commitTime, sample.random)
			is.NotError(t, err)
			is.NotError(t, sample.write(w))
			_, err = w.Close()
			is.NotError(t, err)

			path := filepath.Join("testdata", sample.file)
			if *update {
				is.NotError(t, os.WriteFile(path, b.Bytes(), 0o644))
			}
			stored, err := os.ReadFile(path)
			is.NotError(t, err)
			is.True(t, bytes.Equal(b.Bytes(), stored), "the writer writes other bytes than the sample file")

			h, items, err := readAll(stored, nameOf(stored))
			is.NotError(t, err)
			is.True(t, proto.Equal(withRandom(header(0, sample.parent[:], sample.commitTime), sample.random[:]), h), "header differs")
			is.Equal(t, len(sample.want), len(items))
			for i := range sample.want {
				is.True(t, proto.Equal(sample.want[i].change, items[i].change), "change differs")
				is.True(t, proto.Equal(sample.want[i].annotation, items[i].annotation), "annotation differs")
			}
		})
	}

	t.Run("should cover every field of every message in the schema", func(t *testing.T) {
		seen := map[protoreflect.FullName]bool{}
		for _, sample := range commitSamples() {
			stored, err := os.ReadFile(filepath.Join("testdata", sample.file))
			is.NotError(t, err)
			var whole s4qlpb.CommitObject
			is.NotError(t, proto.Unmarshal(stored, &whole))
			markSet(whole.ProtoReflect(), seen)
		}

		messages := s4qlpb.File_s4ql_v1_commit_proto.Messages()
		for i := range messages.Len() {
			fields := messages.Get(i).Fields()
			for j := range fields.Len() {
				name := fields.Get(j).FullName()
				is.True(t, seen[name], "no sample holds "+string(name))
			}
		}
	})

	t.Run("should cover every value of every enum in the schema but the unspecified one", func(t *testing.T) {
		seen := map[protoreflect.FullName]bool{}
		for _, sample := range commitSamples() {
			stored, err := os.ReadFile(filepath.Join("testdata", sample.file))
			is.NotError(t, err)
			var whole s4qlpb.CommitObject
			is.NotError(t, proto.Unmarshal(stored, &whole))
			markEnums(whole.ProtoReflect(), seen)
		}

		enums := s4qlpb.File_s4ql_v1_commit_proto.Enums()
		for i := range enums.Len() {
			values := enums.Get(i).Values()
			for j := range values.Len() {
				if values.Get(j).Number() == 0 {
					continue
				}
				name := values.Get(j).FullName()
				is.True(t, seen[name], "no sample holds "+string(name))
			}
		}
	})
}

// markEnums in seen the full name of every enum value that is set in m, at any depth.
func markEnums(m protoreflect.Message, seen map[protoreflect.FullName]bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		var values []protoreflect.Value
		if fd.IsList() {
			for i := range v.List().Len() {
				values = append(values, v.List().Get(i))
			}
		} else {
			values = append(values, v)
		}
		for _, v := range values {
			switch {
			case fd.Enum() != nil:
				seen[fd.Enum().Values().ByNumber(v.Enum()).FullName()] = true
			case fd.Message() != nil:
				markEnums(v.Message(), seen)
			}
		}
		return true
	})
}

// markSet in seen the full name of every field that is set in m, at any depth.
func markSet(m protoreflect.Message, seen map[protoreflect.FullName]bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		seen[fd.FullName()] = true
		if fd.Message() == nil {
			return true
		}
		if fd.IsList() {
			for i := range v.List().Len() {
				markSet(v.List().Get(i).Message(), seen)
			}
			return true
		}
		markSet(v.Message(), seen)
		return true
	})
}
