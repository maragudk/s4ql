package format_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

func TestSnapshotPartWriter(t *testing.T) {
	t.Run("should write the bytes of one part message, and give its name, its rows, and its size", func(t *testing.T) {
		b, refs := writeParts(t, "t", 2, format.SnapshotPartSize, []*s4qlpb.Value{integer(1), text("a")}, []*s4qlpb.Value{integer(2), null()})
		is.Equal(t, 1, len(refs))
		is.True(t, proto.Equal(partRef(b[0], 2), refs[0]), refs[0].String())

		var part s4qlpb.SnapshotPart
		is.NotError(t, proto.Unmarshal(b[0], &part))
		is.Equal(t, 1, len(part.GetBatches()))
		want := upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1), text("a")}, []*s4qlpb.Value{integer(2), null()}).GetUpsertRows()
		is.True(t, proto.Equal(want, part.GetBatches()[0]), part.String())
		again, err := proto.MarshalOptions{Deterministic: true}.Marshal(&part)
		is.NotError(t, err)
		is.True(t, bytes.Equal(b[0], again), "the whole message marshals to other bytes")
	})

	t.Run("should end a batch before the row that takes it above 1 MiB", func(t *testing.T) {
		half := strings.Repeat("x", 1<<19)
		b, _ := writeParts(t, "t", 1, format.SnapshotPartSize, []*s4qlpb.Value{text("a" + half)}, []*s4qlpb.Value{text("b" + half)}, []*s4qlpb.Value{text("c")})
		var part s4qlpb.SnapshotPart
		is.NotError(t, proto.Unmarshal(b[0], &part))
		is.Equal(t, 2, len(part.GetBatches()))
		is.Equal(t, 1, len(part.GetBatches()[0].GetRows()))
		is.Equal(t, 2, len(part.GetBatches()[1].GetRows()))
	})

	t.Run("should end a part with the batch that takes it to its size, by its rows alone", func(t *testing.T) {
		var rows [][]*s4qlpb.Value
		for i := range int64(100) {
			rows = append(rows, []*s4qlpb.Value{integer(i), text(strings.Repeat("x", int(i)))})
		}
		all, _ := writeParts(t, "t", 2, 300, rows...)
		is.True(t, len(all) > 10, fmt.Sprint(len(all), " parts"))
		for i, b := range all[:len(all)-1] {
			is.True(t, len(b) >= 300 && len(b) < 700, fmt.Sprintf("part %v is %v bytes", i, len(b)))
		}
		// More rows at the end leave every part but the last as it is.
		fewer, _ := writeParts(t, "t", 2, 300, rows[:60]...)
		for i, b := range fewer[:len(fewer)-1] {
			is.True(t, bytes.Equal(all[i], b), fmt.Sprintf("part %v differs", i))
		}
	})

	t.Run("should take a row that is larger than a part as the only one of its part", func(t *testing.T) {
		b, refs := writeParts(t, "t", 1, 100, []*s4qlpb.Value{text("a")}, []*s4qlpb.Value{text(strings.Repeat("b", 1000))}, []*s4qlpb.Value{text("c")})
		// The first batch is below the size, so the part goes on with the large row.
		is.Equal(t, 2, len(b))
		is.Equal(t, 2, refs[0].GetRows())
		is.Equal(t, 1, refs[1].GetRows())
	})

	t.Run("should refuse a row that the reader refuses, and every call after it", func(t *testing.T) {
		for name, row := range map[string][]*s4qlpb.Value{
			"a value less than the columns": {integer(1)},
			"text with NUL":                 {integer(1), text("a\x00")},
			"a value of no kind":            {integer(1), {}},
		} {
			w := format.NewSnapshotPartWriter(io.Discard, "t", 2, 100)
			_, err := w.Row(row)
			is.True(t, errors.Is(err, format.ErrMalformed), name)
			_, again := w.Row([]*s4qlpb.Value{integer(1), integer(1)})
			is.True(t, again == err, name)
			_, again = w.Close()
			is.True(t, again == err, name)
		}
	})

	t.Run("should refuse a table and a part size that no part can have, from the first call on", func(t *testing.T) {
		for name, w := range map[string]*format.SnapshotPartWriter{
			"no table":              format.NewSnapshotPartWriter(io.Discard, "", 1, 100),
			"a table name with NUL": format.NewSnapshotPartWriter(io.Discard, "a\x00b", 1, 100),
			"no columns":            format.NewSnapshotPartWriter(io.Discard, "t", 0, 100),
			"a part size of 0":      format.NewSnapshotPartWriter(io.Discard, "t", 1, 0),
		} {
			var row []*s4qlpb.Value
			if name != "no columns" {
				row = append(row, integer(1))
			}
			taken, err := w.Row(row)
			is.True(t, !taken && errors.Is(err, format.ErrMalformed), name, ": ", err)
			_, err = w.Close()
			is.True(t, errors.Is(err, format.ErrMalformed), name)
		}
	})

	t.Run("should refuse to close a part without rows, and to write after the close", func(t *testing.T) {
		_, err := format.NewSnapshotPartWriter(io.Discard, "t", 1, 100).Close()
		is.True(t, errors.Is(err, format.ErrMalformed))
		w := format.NewSnapshotPartWriter(io.Discard, "t", 1, 100)
		_, err = w.Row([]*s4qlpb.Value{integer(1)})
		is.NotError(t, err)
		_, err = w.Close()
		is.NotError(t, err)
		_, err = w.Row([]*s4qlpb.Value{integer(2)})
		is.True(t, err != nil)
	})

	t.Run("should pass on the error of the underlying writer", func(t *testing.T) {
		w := format.NewSnapshotPartWriter(&failingWriter{err: errors.New("no room")}, "t", 1, 100)
		_, err := w.Row([]*s4qlpb.Value{integer(1)})
		is.NotError(t, err)
		_, err = w.Close()
		is.True(t, err != nil && !errors.Is(err, format.ErrMalformed))
	})
}

func TestSnapshotPartReader(t *testing.T) {
	ct := twoColumns().GetCreateTable()
	good := upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(1), integer(2)}).GetUpsertRows()

	t.Run("should read the batches of a part in their order, however the bytes come", func(t *testing.T) {
		b := join(record(1, good), record(1, upsertRows("t", []uint32{0, 1}, []*s4qlpb.Value{integer(2), null()}).GetUpsertRows()))
		for _, r := range []io.Reader{bytes.NewReader(b), iotest.OneByteReader(bytes.NewReader(b))} {
			batches, err := readPart(r, ct, partRef(b, 2))
			is.NotError(t, err)
			is.Equal(t, 2, len(batches))
			is.True(t, proto.Equal(good, batches[0]))
		}
	})

	batch := func(table string, columns []uint32, rows ...[]*s4qlpb.Value) []byte {
		return record(1, upsertRows(table, columns, rows...).GetUpsertRows())
	}
	two := []*s4qlpb.Value{integer(1), integer(2)}
	for _, test := range []struct {
		name string
		b    []byte
		rows uint64
		kind error
		why  string
	}{
		{"a batch of another table", batch("u", []uint32{0, 1}, two), 1, format.ErrMalformed, `record 1.table is "u", in a part of the table "t"`},
		{"a batch whose columns are permuted", batch("t", []uint32{1, 0}, two), 1, format.ErrMalformed, "record 1.columns[0] is column 1"},
		{"a batch without a column", batch("t", []uint32{0}, two[:1]), 1, format.ErrMalformed, "lists 1 of the 2 columns"},
		{"a batch with a column more", batch("t", []uint32{0, 1, 2}, append(two, null())), 1, format.ErrMalformed, "lists 3 of the 2 columns"},
		{"a batch without rows", batch("t", []uint32{0, 1}), 1, format.ErrMalformed, "has no rows"},
		{"a row without a value", batch("t", []uint32{0, 1}, two[:1]), 1, format.ErrMalformed, "has 1 values for 2 columns"},
		{"fewer rows than the head says", batch("t", []uint32{0, 1}, two), 2, format.ErrMalformed, "has 1 rows in "},
		{"more rows than the head says", batch("t", []uint32{0, 1}, two, []*s4qlpb.Value{integer(2), integer(2)}), 1, format.ErrMalformed, "has 2 rows in "},
		{"a field that this version does not know", join(record(1, good), record(2, good)), 1, format.ErrNewerVersion, "record 2 is field 2 of the snapshot part"},
		{"a batch with a field that this version does not know", record(1, withUnknown(proto.CloneOf(good), 9, protowire.BytesType)), 1, format.ErrNewerVersion, "holds field 9"},
		{"an end inside a batch", record(1, good)[:10], 1, format.ErrMalformed, "snapshot part ends inside record 1"},
		{"no Protocol Buffers", []byte{0x0a, 0x01, 0xff}, 1, format.ErrMalformed, "record 1"},
		{"no bytes", nil, 1, format.ErrMalformed, "has 0 rows in 0 bytes"},
	} {
		t.Run("should refuse a part with "+test.name, func(t *testing.T) {
			_, err := readPart(bytes.NewReader(test.b), ct, partRef(test.b, test.rows))
			is.True(t, errors.Is(err, test.kind), fmt.Sprint(err))
			is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			is.True(t, strings.Contains(err.Error(), nameOf(test.b).String()), "the error does not name the part: "+err.Error())

			// Under another name, the bytes are damaged, and nothing else is said of them.
			ref := partRef(test.b, test.rows)
			ref.SetName(bytes.Repeat([]byte{1}, 32))
			_, err = readPart(bytes.NewReader(test.b), ct, ref)
			is.True(t, errors.Is(err, format.ErrNameMismatch), fmt.Sprint(err))
			is.True(t, !errors.Is(err, test.kind), err.Error())
		})
	}

	t.Run("should refuse a part of another size than the head says", func(t *testing.T) {
		b := record(1, good)
		ref := partRef(b, 1)
		ref.SetBytes(uint64(len(b)) + 1)
		_, err := readPart(bytes.NewReader(b), ct, ref)
		is.True(t, errors.Is(err, format.ErrMalformed), fmt.Sprint(err))
	})

	t.Run("should pass on an error of the reader, and give it again", func(t *testing.T) {
		broken := errors.New("the connection broke")
		b := record(1, good)
		r := format.NewSnapshotPartReader(io.MultiReader(bytes.NewReader(b[:10]), &errorReader{err: broken}), ct, partRef(b, 1))
		for range 2 {
			_, err := r.Next()
			is.True(t, errors.Is(err, broken), fmt.Sprint(err))
			is.True(t, !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNameMismatch))
		}
	})
}

func TestReadSnapshot(t *testing.T) {
	t.Run("should read back what WriteSnapshot writes, which is the bytes of the message", func(t *testing.T) {
		s := exampleSnapshot()
		var b bytes.Buffer
		name, err := format.WriteSnapshot(&b, s)
		is.NotError(t, err)
		is.Equal(t, nameOf(b.Bytes()), name)
		got, err := format.ReadSnapshot(iotest.HalfReader(bytes.NewReader(b.Bytes())), name)
		is.NotError(t, err)
		is.True(t, proto.Equal(s, got), got.String())
	})

	t.Run("should take a snapshot of no tables", func(t *testing.T) {
		s := exampleSnapshot()
		s.SetTables(nil)
		var b bytes.Buffer
		name, err := format.WriteSnapshot(&b, s)
		is.NotError(t, err)
		_, err = format.ReadSnapshot(&b, name)
		is.NotError(t, err)
	})

	for _, test := range []struct {
		name   string
		change func(s *s4qlpb.Snapshot)
		kind   error
		why    string
	}{
		{"no header", func(s *s4qlpb.Snapshot) { s.ClearHeader() }, format.ErrMalformed, "header"},
		{"no version", func(s *s4qlpb.Snapshot) { s.GetHeader().ClearVersion() }, format.ErrMalformed, "header has no version"},
		{"a newer version", func(s *s4qlpb.Snapshot) { s.GetHeader().SetVersion(1) }, format.ErrNewerVersion, "header has version 1"},
		{"a field of the header that this version does not know", func(s *s4qlpb.Snapshot) { withUnknown(s.GetHeader(), 9, protowire.VarintType) }, format.ErrNewerVersion, "holds field 9"},
		{"a commit that is no name", func(s *s4qlpb.Snapshot) { s.GetHeader().SetCommit([]byte{1}) }, format.ErrMalformed, "header.commit is 1 bytes, not 32"},
		{"the empty log", func(s *s4qlpb.Snapshot) { s.GetHeader().SetCommit(format.EmptyLog[:]) }, format.ErrMalformed, "header.commit is the empty log"},
		{"no commit objects", func(s *s4qlpb.Snapshot) { s.GetHeader().SetCommits(0) }, format.ErrMalformed, "counts 0 commit objects"},
		{"fewer bytes than commit objects", func(s *s4qlpb.Snapshot) { s.GetHeader().SetLogBytes(2) }, format.ErrMalformed, "counts 3 commit objects of 2 bytes"},
		{"more bytes than 63 bits hold", func(s *s4qlpb.Snapshot) { s.GetHeader().SetLogBytes(1 << 63) }, format.ErrMalformed, "of 9223372036854775808 bytes"},
		{"two tables of one name", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetTable().SetTable("DOCS") }, format.ErrMalformed, `has the name "DOCS"`},
		{"an index of the name of a table", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetIndexes()[0].SetIndex("Docs") }, format.ErrMalformed, `tables[1].indexes[0] has the name "Docs"`},
		{"two indexes of one name", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetIndexes()[0].SetIndex("USERS_B") }, format.ErrMalformed, `tables[1].indexes[1] has the name "users_b"`},
		{"an index on another table", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetIndexes()[0].SetTable("docs") }, format.ErrMalformed, `indexes[0] is on the table "docs"`},
		{"an index on a column that the table does not have", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetIndexes()[0].GetColumns()[0].SetColumn(9) }, format.ErrMalformed, "indexes[0].columns[0] is column 9 of 2"},
		{"an index without columns", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetIndexes()[0].SetColumns(nil) }, format.ErrMalformed, "indexes[0] has no columns"},
		{"a table without a primary key", func(s *s4qlpb.Snapshot) { s.GetTables()[0].GetTable().SetPrimaryKey(nil) }, format.ErrMalformed, "tables[0].table has no primary key"},
		{"a column of a type that this version does not know", func(s *s4qlpb.Snapshot) { s.GetTables()[0].GetTable().GetColumns()[1].SetType(99) }, format.ErrNewerVersion, "tables[0].table.columns[1].type is 99"},
		{"a table with a field that this version does not know", func(s *s4qlpb.Snapshot) { withUnknown(s.GetTables()[0], 5, protowire.BytesType) }, format.ErrNewerVersion, "tables[0] holds field 5"},
		{"a field that this version does not know", func(s *s4qlpb.Snapshot) { withUnknown(s, 3, protowire.BytesType) }, format.ErrNewerVersion, "field 3"},
		{"a part whose name is no name", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetParts()[1].SetName([]byte{1}) }, format.ErrMalformed, "parts[1] has a name of 1 bytes"},
		{"a part without rows", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetParts()[1].SetRows(0) }, format.ErrMalformed, "parts[1] has 0 rows in"},
		{"a part without bytes", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetParts()[1].SetBytes(0) }, format.ErrMalformed, "rows in 0 bytes"},
		{"parts of more rows than the table", func(s *s4qlpb.Snapshot) { s.GetTables()[1].GetParts()[0].SetRows(1 << 63) }, format.ErrMalformed, "parts[0] has 9223372036854775808 rows, and 5 of the 5"},
		{"parts of fewer rows than the table", func(s *s4qlpb.Snapshot) { s.GetTables()[1].SetRows(6) }, format.ErrMalformed, "parts hold 1 rows fewer than the 6"},
		{"rows and no part", func(s *s4qlpb.Snapshot) { s.GetTables()[0].SetRows(1) }, format.ErrMalformed, "parts hold 1 rows fewer than the 1"},
	} {
		t.Run("should refuse a snapshot with "+test.name+", and WriteSnapshot too", func(t *testing.T) {
			s := exampleSnapshot()
			test.change(s)
			var none bytes.Buffer
			_, err := format.WriteSnapshot(&none, s)
			is.True(t, errors.Is(err, test.kind), fmt.Sprint(err))
			is.Equal(t, 0, none.Len())

			b, err := proto.MarshalOptions{Deterministic: true}.Marshal(s)
			is.NotError(t, err)
			_, err = format.ReadSnapshot(bytes.NewReader(b), nameOf(b))
			is.True(t, errors.Is(err, test.kind), fmt.Sprint(err))
			is.True(t, strings.Contains(err.Error(), test.why), err.Error())
			_, err = format.ReadSnapshot(bytes.NewReader(b), format.Name{1})
			is.True(t, errors.Is(err, format.ErrNameMismatch) && !errors.Is(err, test.kind), fmt.Sprint(err))
		})
	}

	t.Run("should refuse a second header, a header that is not first, and bytes that are cut short", func(t *testing.T) {
		s := exampleSnapshot()
		h, table := record(1, s.GetHeader()), record(2, s.GetTables()[0])
		for _, b := range [][]byte{join(h, h), join(h, table, h), join(table, h), table, nil, join(h, table[:5]), join(h, []byte{0x12, 0x01, 0xff})} {
			_, err := format.ReadSnapshot(bytes.NewReader(b), nameOf(b))
			is.True(t, errors.Is(err, format.ErrMalformed), fmt.Sprint(err))
		}
	})
}

// TestSnapshotSamples reads the sample objects of a snapshot in testdata, and checks that they are what the
// current code writes, since the format is a draft. Run it with -update to write them again.
func TestSnapshotSamples(t *testing.T) {
	parts, refs := writeParts(t, "docs", 2, 60, []*s4qlpb.Value{integer(1), text("")}, []*s4qlpb.Value{integer(2), null()}, []*s4qlpb.Value{integer(3), text(strings.Repeat("é", 40))}, []*s4qlpb.Value{integer(4), text("d")})
	is.Equal(t, 2, len(parts))
	s := exampleSnapshot()
	s.GetTables()[0].SetRows(4)
	s.GetTables()[0].SetParts(refs)
	// Every foreign key of children finds its table and its unique columns in the sample.
	s.SetTables([]*s4qlpb.SnapshotTable{snapshotTable(unique(children(), 0, []uint32{1, 0}), nil), s.GetTables()[0], snapshotTable(createTable("n", []string{"id"}, []uint32{0}), nil), snapshotTable(createTable("users", []string{"email"}, []uint32{0}), nil)})
	var head bytes.Buffer
	_, err := format.WriteSnapshot(&head, s)
	is.NotError(t, err)
	files := map[string][]byte{"snapshot-v0-head.bin": head.Bytes(), "snapshot-v0-part-1.bin": parts[0], "snapshot-v0-part-2.bin": parts[1]}
	stored := map[string][]byte{}
	for file, b := range files {
		path := filepath.Join("testdata", file)
		if *update {
			is.NotError(t, os.WriteFile(path, b, 0o644))
		}
		stored[file], err = os.ReadFile(path)
		is.NotError(t, err)
		is.True(t, bytes.Equal(b, stored[file]), "the writer writes other bytes than "+file)
	}
	got, err := format.ReadSnapshot(bytes.NewReader(stored["snapshot-v0-head.bin"]), nameOf(stored["snapshot-v0-head.bin"]))
	is.NotError(t, err)
	is.True(t, proto.Equal(s, got), "the head differs")
	seen := map[protoreflect.FullName]bool{}
	for i, ref := range got.GetTables()[1].GetParts() {
		b := stored[fmt.Sprintf("snapshot-v0-part-%v.bin", i+1)]
		_, err := readPart(bytes.NewReader(b), got.GetTables()[1].GetTable(), ref)
		is.NotError(t, err)
		var part s4qlpb.SnapshotPart
		is.NotError(t, proto.Unmarshal(b, &part))
		markSet(part.ProtoReflect(), seen)
	}
	markSet(got.ProtoReflect(), seen)

	messages := s4qlpb.File_s4ql_v1_snapshot_proto.Messages()
	for i := range messages.Len() {
		fields := messages.Get(i).Fields()
		for j := range fields.Len() {
			name := fields.Get(j).FullName()
			is.True(t, seen[name], "no sample holds "+string(name))
		}
	}
}

func FuzzReadSnapshot(f *testing.F) {
	for _, file := range []string{"snapshot-v0-head.bin", "snapshot-v0-part-1.bin", "snapshot-v0-part-2.bin"} {
		b, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	var b bytes.Buffer
	if _, err := format.WriteSnapshot(&b, exampleSnapshot()); err != nil {
		f.Fatal(err)
	}
	f.Add(b.Bytes())
	f.Add([]byte{})

	check := func(t *testing.T, err error) {
		if !errors.Is(err, format.ErrMalformed) && !errors.Is(err, format.ErrNewerVersion) || errors.Is(err, format.ErrNameMismatch) {
			t.Fatalf("the refusal is of no kind: %v", err)
		}
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		if s, err := format.ReadSnapshot(bytes.NewReader(input), nameOf(input)); err != nil {
			check(t, err)
		} else {
			// What is read is written again, and read as the same.
			var b bytes.Buffer
			name, err := format.WriteSnapshot(&b, s)
			if err != nil {
				t.Fatalf("the writer refuses what the reader accepts: %v", err)
			}
			again, err := format.ReadSnapshot(&b, name)
			if err != nil || !proto.Equal(s, again) {
				t.Fatalf("the head is read as\n%v\nand then as\n%v\n%v", s, again, err)
			}
		}
		// As a part: of the table and with the rows that its message has.
		var part s4qlpb.SnapshotPart
		uerr := proto.Unmarshal(input, &part)
		ct := createTable("docs", []string{"id"}, []uint32{0}).GetCreateTable()
		var rows uint64
		for _, ur := range part.GetBatches() {
			ct = createTable(ur.GetTable(), manyNames(len(ur.GetColumns())), []uint32{0}).GetCreateTable()
			rows += uint64(len(ur.GetRows()))
		}
		batches, err := readPart(bytes.NewReader(input), ct, partRef(input, rows))
		if err != nil {
			check(t, err)
		} else if uerr != nil || len(batches) != len(part.GetBatches()) {
			t.Fatalf("the part has %v batches, and its message %v: %v", len(batches), len(part.GetBatches()), uerr)
		}
		if _, err := readPart(bytes.NewReader(input), ct, s4qlpb.SnapshotPartRef_builder{Name: bytes.Repeat([]byte{7}, 32), Rows: new(rows), Bytes: new(uint64(len(input)))}.Build()); !errors.Is(err, format.ErrNameMismatch) {
			t.Fatalf("a part under another name is not a mismatch: %v", err)
		}
	})
}

func TestSnapshotPartWriter_negativeZero(t *testing.T) {
	parts, refs := writeParts(t, "t", 2, 1<<20, []*s4qlpb.Value{realValue(math.Copysign(0, -1)), realValue(0)})
	batches, err := readPart(bytes.NewReader(parts[0]), createTable("t", manyNames(2), []uint32{0}).GetCreateTable(), refs[0])
	is.NotError(t, err)
	row := batches[0].GetRows()[0].GetValues()
	is.True(t, row[0].HasReal() && row[0].GetReal() == 0 && math.Signbit(row[0].GetReal()), "-0.0 lost its sign")
	is.True(t, row[1].HasReal() && row[1].GetReal() == 0 && !math.Signbit(row[1].GetReal()), "0.0 got a sign")
}

// FuzzSnapshotPartWriter writes rows that the input chooses in parts of a size that it chooses, and checks that
// the reader reads them back, in their order, and that a part ends where its size says.
func FuzzSnapshotPartWriter(f *testing.F) {
	f.Add([]byte{0, 2, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add(bytes.Repeat([]byte{30, 1, 3, 5, 'a', 'b', 0, 0, 1}, 40))
	f.Fuzz(func(t *testing.T, input []byte) {
		in := &fuzzInput{b: input}
		size, columns := 1+int(in.byte()), 1+int(in.byte()%3)
		var rows [][]*s4qlpb.Value
		for in.more() && len(rows) < 200 {
			row := make([]*s4qlpb.Value, columns)
			for i := range row {
				row[i] = in.value()
			}
			rows = append(rows, row)
		}
		if len(rows) == 0 {
			return
		}
		parts, refs := writeParts(t, "t", columns, size, rows...)
		ct := createTable("t", manyNames(columns), []uint32{0}).GetCreateTable()
		at := 0
		for i, b := range parts {
			batches, err := readPart(bytes.NewReader(b), ct, refs[i])
			if err != nil {
				t.Fatal(err)
			}
			if i < len(parts)-1 && len(b) < size {
				t.Fatalf("part %v of %v is %v bytes, below %v", i, len(parts), len(b), size)
			}
			for _, ur := range batches {
				for _, row := range ur.GetRows() {
					if at == len(rows) || !proto.Equal(s4qlpb.Row_builder{Values: rows[at]}.Build(), row) {
						t.Fatalf("row %v differs", at)
					}
					at++
				}
			}
		}
		if at != len(rows) {
			t.Fatalf("%v rows are read of %v", at, len(rows))
		}
	})
}

// writeParts of the rows of a table, each of the size partSize.
func writeParts(t *testing.T, table string, columns, partSize int, rows ...[]*s4qlpb.Value) ([][]byte, []*s4qlpb.SnapshotPartRef) {
	t.Helper()
	var parts [][]byte
	var refs []*s4qlpb.SnapshotPartRef
	for len(rows) > 0 {
		var b bytes.Buffer
		w := format.NewSnapshotPartWriter(&b, table, columns, partSize)
		for len(rows) > 0 {
			ok, err := w.Row(rows[0])
			is.NotError(t, err)
			if !ok {
				break
			}
			rows = rows[1:]
		}
		ref, err := w.Close()
		is.NotError(t, err)
		parts, refs = append(parts, b.Bytes()), append(refs, ref)
	}
	return parts, refs
}

// partRef of a part with the bytes b and the given number of rows.
func partRef(b []byte, rows uint64) *s4qlpb.SnapshotPartRef {
	name := sha256.Sum256(b)
	return s4qlpb.SnapshotPartRef_builder{Name: name[:], Rows: new(rows), Bytes: new(uint64(len(b)))}.Build()
}

// readPart to its end.
func readPart(r io.Reader, ct *s4qlpb.CreateTable, ref *s4qlpb.SnapshotPartRef) ([]*s4qlpb.UpsertRows, error) {
	pr := format.NewSnapshotPartReader(r, ct, ref)
	var batches []*s4qlpb.UpsertRows
	for {
		ur, err := pr.Next()
		if errors.Is(err, io.EOF) {
			return batches, nil
		}
		if err != nil {
			return nil, err
		}
		batches = append(batches, ur)
	}
}

func snapshotTable(c *s4qlpb.Change, indexes []*s4qlpb.CreateIndex, parts ...*s4qlpb.SnapshotPartRef) *s4qlpb.SnapshotTable {
	t := s4qlpb.SnapshotTable_builder{Table: c.GetCreateTable(), Indexes: indexes, Parts: parts}
	var rows uint64
	for _, p := range parts {
		rows += p.GetRows()
	}
	if rows > 0 {
		t.Rows = new(rows)
	}
	return t.Build()
}

// exampleSnapshot of two tables, the first without rows and the second with two indexes and two parts.
func exampleSnapshot() *s4qlpb.Snapshot {
	commit := sha256.Sum256([]byte("commit"))
	return s4qlpb.Snapshot_builder{
		Header: s4qlpb.SnapshotHeader_builder{Version: new(uint32(0)), Commit: commit[:], Commits: new(uint64(3)), LogBytes: new(uint64(1000))}.Build(),
		Tables: []*s4qlpb.SnapshotTable{
			snapshotTable(nullable(createTypedTable("docs", []string{"id", "body"}, []s4qlpb.Type{s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_TEXT}, []uint32{0}), 1),
				[]*s4qlpb.CreateIndex{createIndex("docs_body", "docs", descending(1)).GetCreateIndex()}),
			snapshotTable(createTable("users", []string{"id", "age"}, []uint32{0}),
				[]*s4qlpb.CreateIndex{createIndex("users_z", "users", ascending(1)).GetCreateIndex(), uniqueIndex(createIndex("users_b", "users", ascending(1), descending(0))).GetCreateIndex()},
				partRef([]byte("one"), 2), partRef([]byte("two"), 3)),
		},
	}.Build()
}

func manyNames(n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprint("c", i)
	}
	return names
}
