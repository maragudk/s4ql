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
		{name: "should refuse a change of a kind it does not know as newer", b: changeRecord(withUnknown(&s4qlpb.Change{}, 7, protowire.BytesType))},
		{name: "should refuse a change with a known kind and a field it does not know as newer", b: changeRecord(withUnknown(dropTable("t"), 8, protowire.VarintType))},
		{name: "should refuse a field it does not know in create index as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createIndex("i", "t", ascending(0))
			withUnknown(c.GetCreateIndex(), 4, protowire.VarintType)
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
			withUnknown(c.GetCreateTable(), 4, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a field it does not know in a column as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a", "b"}, []uint32{0})
			withUnknown(c.GetCreateTable().GetColumns()[1], 4, protowire.VarintType)
			return c
		}())},
		{name: "should refuse a default of a kind it does not know as newer", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, withUnknown(&s4qlpb.Value{}, 6, protowire.BytesType)))},
		{name: "should refuse a default with a known kind and a field it does not know as newer", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, withUnknown(integer(1), 7, protowire.VarintType)))},
		{name: "should refuse a type it does not know as newer", b: changeRecord(func() *s4qlpb.Change {
			c := createTable("t", []string{"a"}, []uint32{0})
			c.GetCreateTable().GetColumns()[0].SetType(s4qlpb.Type(6))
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
		{name: "should refuse a default without a kind", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, &s4qlpb.Value{})), why: "columns[1].default has no kind"},
		{name: "should refuse a default that is a real for a column of type INT", b: changeRecord(withDefault(createTable("t", []string{"a", "b"}, []uint32{0}), 1, realValue(1))), why: "columns[1].default is a value of kind real, which a column of type TYPE_INT does not hold"},
		{name: "should refuse a default that is text for a column of type INTEGER", b: changeRecord(withDefault(createTypedTable("t", []string{"a"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INTEGER}, []uint32{0}), 0, text("1"))), why: "columns[0].default is a value of kind text, which a column of type TYPE_INTEGER does not hold"},
		{name: "should refuse a default that is an integer for a column of type REAL", b: changeRecord(withDefault(everyType(), 2, integer(1))), why: "columns[2].default is a value of kind integer, which a column of type TYPE_REAL does not hold"},
		{name: "should refuse a default that is a blob for a column of type TEXT", b: changeRecord(withDefault(everyType(), 3, blob([]byte("a")))), why: "columns[3].default is a value of kind blob, which a column of type TYPE_TEXT does not hold"},
		{name: "should refuse a default that is text for a column of type BLOB", b: changeRecord(withDefault(everyType(), 4, text("a"))), why: "columns[4].default is a value of kind text, which a column of type TYPE_BLOB does not hold"},
		{name: "should refuse a default that is a real that is NaN", b: changeRecord(withDefault(everyType(), 2, realValue(math.NaN()))), why: "columns[2].default is a real that is NaN"},
		{name: "should refuse a default that is a real that is infinite", b: changeRecord(withDefault(everyType(), 2, realValue(math.Inf(1)))), why: "columns[2].default is a real that is infinite"},
		{name: "should refuse a default that is a real that is -0.0", b: changeRecord(withDefault(everyType(), 2, realValue(math.Copysign(0, -1)))), why: "columns[2].default is a real that is -0.0"},
		{name: "should refuse a default that is text with the character NUL", b: changeRecord(withDefault(everyType(), 3, text("a\x00b"))), why: "columns[3].default is text that holds the character NUL"},
		{name: "should refuse a default that is text that is not valid UTF-8", b: changeRecord(rawChange(1, join(
			protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("t")),
			protowire.AppendBytes(protowire.AppendTag(nil, 2, protowire.BytesType), join(
				protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), []byte("a")),
				protowire.AppendVarint(protowire.AppendTag(nil, 2, protowire.VarintType), uint64(s4qlpb.Type_TYPE_TEXT)),
				protowire.AppendBytes(protowire.AppendTag(nil, 4, protowire.BytesType),
					protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), []byte("\xff"))),
			)),
			protowire.AppendVarint(protowire.AppendTag(nil, 3, protowire.VarintType), 0),
		))), why: "record 2: string field contains invalid UTF-8"},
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
	f.Add(changeRecord(withUnknown(&s4qlpb.Change{}, 7, protowire.BytesType)))
	f.Add(changeRecord(createIndex("i", "t", ascending(0), descending(0))))
	f.Add(join(record(1, testHeader()), record(3, withUnknown(&s4qlpb.Annotation{}, 2, protowire.BytesType))))
	f.Add(changeRecord(upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1)})))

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

// nullable makes the columns at the given positions of the create table c take NULL, and returns c.
func nullable(c *s4qlpb.Change, positions ...int) *s4qlpb.Change {
	for _, position := range positions {
		c.GetCreateTable().GetColumns()[position].SetNullable(true)
	}
	return c
}

// withDefault gives the column at position of the create table c the default v, and returns c.
func withDefault(c *s4qlpb.Change, position int, v *s4qlpb.Value) *s4qlpb.Change {
	c.GetCreateTable().GetColumns()[position].SetDefault(v)
	return c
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
					w.CreateTable(withDefault(nullable(createTable("kv", []string{"a", "b", "c"}, []uint32{1, 0}), 2), 2, null()).GetCreateTable()),
					w.UpsertRow("kv", []uint32{0, 1, 2}, []*s4qlpb.Value{integer(-7), text("ü"), realValue(2.5)}),
					w.UpsertRow("kv", []uint32{0, 1, 2}, []*s4qlpb.Value{integer(8), text(""), blob([]byte{0, 0xff})}),
					w.UpsertRow("kv", []uint32{1, 0, 2}, []*s4qlpb.Value{text("x"), integer(9), null()}),
					w.UpsertRow("kv", []uint32{0, 1}, []*s4qlpb.Value{integer(-7), text("ü")}),
					w.DeleteRow("kv", []*s4qlpb.Value{text("x"), integer(9)}),
					w.DeleteRow("kv", []*s4qlpb.Value{text(""), integer(8)}),
					w.DropTable("users"),
					w.CreateTable(everyDefault().GetCreateTable()),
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
				{change: withDefault(nullable(createTable("kv", []string{"a", "b", "c"}, []uint32{1, 0}), 2), 2, null())},
				{change: upsertRows("kv", []uint32{0, 1, 2},
					[]*s4qlpb.Value{integer(-7), text("ü"), realValue(2.5)},
					[]*s4qlpb.Value{integer(8), text(""), blob([]byte{0, 0xff})})},
				{change: upsertRows("kv", []uint32{1, 0, 2}, []*s4qlpb.Value{text("x"), integer(9), null()})},
				{change: upsertRows("kv", []uint32{0, 1}, []*s4qlpb.Value{integer(-7), text("ü")})},
				{change: deleteRows("kv", []*s4qlpb.Value{text("x"), integer(9)}, []*s4qlpb.Value{text(""), integer(8)})},
				{change: dropTable("users")},
				{change: everyDefault()},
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
	}
}

// everyDefault is [everyType] with a default for each column but the last, of its type, and one
// of NULL for the last, which does not take NULL.
func everyDefault() *s4qlpb.Change {
	return withDefault(withDefault(withDefault(withDefault(withDefault(everyType(), 0, integer(-1)), 1, integer(0)), 2, realValue(0.5)), 3, text("it's")), 4, null())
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
