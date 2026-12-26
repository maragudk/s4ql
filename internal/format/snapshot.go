package format

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"

	"google.golang.org/protobuf/encoding/protowire"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// SnapshotPartSize is the size in bytes at which a part of a snapshot ends: with the batch of rows that
// takes it there. So a part is at most a batch larger, about one MiB, or a row, if one is larger. It
// is part of what makes two snapshots of one commit the same bytes.
const SnapshotPartSize = 64 << 20

// SnapshotVersion is the version of the snapshot format that this package reads and writes, which the header of
// every snapshot holds.
const SnapshotVersion = 0

// batchesField is the number of the field of a [s4qlpb.SnapshotPart] that holds its batches.
var batchesField = fieldNumber(&s4qlpb.SnapshotPart{}, "batches")

// WriteSnapshot writes the head s of a snapshot to w, in one call of Write, and gives its name. It refuses
// what [ReadSnapshot] refuses. The same head is the same bytes with the same version of the Protocol
// Buffers library.
func WriteSnapshot(w io.Writer, s *s4qlpb.Snapshot) (Name, error) {
	if err := checkSnapshot(s); err != nil {
		return Name{}, in(err, "snapshot")
	}
	if _, err := checkRecordSize(s, MaxRecordSize); err != nil {
		return Name{}, in(err, "snapshot")
	}
	b, err := marshalOptions.Marshal(s)
	if err != nil {
		return Name{}, err
	}
	if _, err := w.Write(b); err != nil {
		return Name{}, err
	}
	return sha256.Sum256(b), nil
}

// ReadSnapshot reads the head of a snapshot with the given name from r, to its end. The whole head is in
// memory: the schema, and some 50 bytes for each part.
//
// It refuses, as a [CommitReader] does:
//
//   - a header that is missing, not first, or given twice; one with a version other than 0, or with a
//     commit that is not 32 bytes or is [EmptyLog]; and one that counts no commit objects, fewer
//     bytes than commit objects, or more than 63 bits hold
//   - a field or an enum value that it does not know
//   - a table and an index that a [CommitReader] refuses in a create table and a create index, an index
//     on another table or on a column that its table does not have, tables that are not in the order of
//     their names, and two tables or indexes of one name
//   - a part whose name is not 32 bytes, or without rows or bytes, and parts that do not hold as many
//     rows as their table has
//   - bytes that are not Protocol Buffers, and a table larger than [MaxRecordSize]
//
// Bytes that do not match the name are reported as that, before any other refusal.
func ReadSnapshot(r io.Reader, name Name) (*s4qlpb.Snapshot, error) {
	s := &s4qlpb.Snapshot{}
	headerField := fieldNumber(s, "header")
	rr := newRecordReader(r, name, "snapshot", headerField, fieldNumber(s, "tables"))
	for {
		num, b, err := rr.readRecord()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, rr.fail(err)
		}
		path := fmt.Sprintf("record %v", rr.records)
		if (num == headerField) != (rr.records == 1) {
			return nil, rr.fail(fmt.Errorf("%w: %v is not where a snapshot has it: its one header comes first", ErrMalformed, path))
		}
		if num == headerField {
			h := &s4qlpb.SnapshotHeader{}
			if err := unmarshalOptions.Unmarshal(b, h); err != nil {
				return nil, rr.fail(fmt.Errorf("%w: %v: %v", ErrMalformed, path, err))
			}
			s.SetHeader(h)
			continue
		}
		t := &s4qlpb.SnapshotTable{}
		if err := unmarshalOptions.Unmarshal(b, t); err != nil {
			return nil, rr.fail(fmt.Errorf("%w: %v: %v", ErrMalformed, path, err))
		}
		s.SetTables(append(s.GetTables(), t))
	}
	if err := checkSnapshot(s); err != nil {
		return nil, rr.fail(err)
	}
	if Name(rr.hash.Sum(nil)) != name {
		return nil, rr.nameMismatch()
	}
	return s, nil
}

// checkSnapshot is a head as [ReadSnapshot] says.
func checkSnapshot(s *s4qlpb.Snapshot) error {
	if unknown := s.ProtoReflect().GetUnknown(); len(unknown) > 0 {
		num, _, _ := protowire.ConsumeTag(unknown)
		return refuse(ErrNewerVersion, "holds field %v, which this version of s4ql does not know", num)
	}
	if err := checkSnapshotHeader(s.GetHeader()); err != nil {
		return in(err, "header")
	}
	// The names of the tables and the indexes, which share them, by the case of ASCII letters.
	names := map[string]bool{}
	previous := ""
	for i, t := range s.GetTables() {
		if err := checkSnapshotTable(t, names); err != nil {
			return inElement(err, "tables", i)
		}
		name := t.GetTable().GetTable()
		if name <= previous {
			return inElement(refuse(ErrMalformed, "is %q, after %q", name, previous), "tables", i)
		}
		previous = name
	}
	return nil
}

// checkSnapshotHeader of a snapshot, which is nil for one without a header.
func checkSnapshotHeader(h *s4qlpb.SnapshotHeader) error {
	switch {
	case h == nil:
		return refuse(ErrMalformed, "is missing")
	case h.HasVersion() && h.GetVersion() != SnapshotVersion:
		return refuse(ErrNewerVersion, "has version %v, and this version of s4ql reads version %v", h.GetVersion(), SnapshotVersion)
	}
	if err := checkKnown(h.ProtoReflect()); err != nil {
		return err
	}
	commit, err := NameFromBytes(h.GetCommit())
	switch {
	case !h.HasVersion():
		return refuse(ErrMalformed, "has no version")
	case err != nil:
		return in(refuse(ErrMalformed, "is %v bytes, not 32", len(h.GetCommit())), "commit")
	case commit == EmptyLog:
		return in(refuse(ErrMalformed, "is the empty log"), "commit")
	case h.GetCommits() == 0 || h.GetLogBytes() < h.GetCommits() || h.GetLogBytes() > math.MaxInt64:
		return refuse(ErrMalformed, "counts %v commit objects of %v bytes", h.GetCommits(), h.GetLogBytes())
	}
	return nil
}

// checkSnapshotTable is a table with its indexes and its parts, whose names are none of names, to which it
// adds them.
func checkSnapshotTable(t *s4qlpb.SnapshotTable, names map[string]bool) error {
	if err := checkKnown(t.ProtoReflect()); err != nil {
		return err
	}
	take := func(name string) error {
		if names[asciiLower(name)] {
			return refuse(ErrMalformed, "has the name %q, which another table or index has", name)
		}
		names[asciiLower(name)] = true
		return nil
	}
	if err := checkCreateTable(t.GetTable()); err != nil {
		return in(err, "table")
	}
	if err := take(t.GetTable().GetTable()); err != nil {
		return in(err, "table")
	}
	for i, ci := range t.GetIndexes() {
		if err := checkCreateIndex(ci); err != nil {
			return inElement(err, "indexes", i)
		}
		if err := take(ci.GetIndex()); err != nil {
			return inElement(err, "indexes", i)
		}
		if ci.GetTable() != t.GetTable().GetTable() {
			return inElement(refuse(ErrMalformed, "is on the table %q", ci.GetTable()), "indexes", i)
		}
		for j, c := range ci.GetColumns() {
			if n := len(t.GetTable().GetColumns()); c.GetColumn() >= uint32(n) {
				return inElement(inElement(refuse(ErrMalformed, "is column %v of %v", c.GetColumn(), n), "columns", j), "indexes", i)
			}
		}
	}
	left := t.GetRows()
	for i, p := range t.GetParts() {
		switch {
		case len(p.GetName()) != len(Name{}):
			return inElement(refuse(ErrMalformed, "has a name of %v bytes, not 32", len(p.GetName())), "parts", i)
		case p.GetRows() == 0 || p.GetBytes() == 0:
			return inElement(refuse(ErrMalformed, "has %v rows in %v bytes", p.GetRows(), p.GetBytes()), "parts", i)
		case p.GetRows() > left:
			return inElement(refuse(ErrMalformed, "has %v rows, and %v of the %v of its table are left", p.GetRows(), left, t.GetRows()), "parts", i)
		}
		left -= p.GetRows()
	}
	if left > 0 {
		return in(refuse(ErrMalformed, "hold %v rows fewer than the %v of their table", left, t.GetRows()), "parts")
	}
	return nil
}

// SnapshotPartWriter of one part of a snapshot, which writes the rows of a table as a stream of batches,
// each in one call of Write, so that it never holds more than one batch, or one row that is larger, in
// memory. Where the batches and the part end depends on the rows alone.
type SnapshotPartWriter struct {
	w    io.Writer
	hash hash.Hash
	err  error

	table    string
	columns  []uint32
	partSize int
	batch    batch
	rows     uint64
	size     uint64
}

// NewSnapshotPartWriter that writes a part with rows of the table, which has the given number of columns, to
// w. The part is full, as [SnapshotPartWriter.Row] says, once its batches reach partSize bytes, and a batch is
// no larger than that unless it is of one row. Snapshots with parts of [SnapshotPartSize] are the same for the
// same rows. A name that no table can have, no columns, and a partSize below 1 are refused by every call.
func NewSnapshotPartWriter(w io.Writer, table string, columns, partSize int) *SnapshotPartWriter {
	pw := &SnapshotPartWriter{w: w, hash: sha256.New(), table: table, partSize: partSize}
	for i := range columns {
		pw.columns = append(pw.columns, uint32(i))
	}
	if err := checkIdentifier(table); err != nil {
		pw.err = in(err, "table")
	} else if err := checkColumnPositions(pw.columns); err != nil {
		pw.err = err
	} else if partSize < 1 {
		pw.err = refuse(ErrMalformed, "a part of a snapshot cannot be of %v bytes", partSize)
	}
	return pw
}

// Row of the table: a value for each column, in the order of the table. It reports false, and has not
// taken the row, if the part is full: the part can then only be closed, and the row begins the next one. The
// first row of a part is always taken. The writer copies the values before it returns.
//
// It refuses what a [SnapshotPartReader] refuses. After an error, every call returns the same error, and
// what was written is no part.
func (w *SnapshotPartWriter) Row(values []*s4qlpb.Value) (bool, error) {
	if w.err != nil {
		return false, w.err
	}
	row := s4qlpb.Row_builder{Values: values}.Build()
	if err := checkKnown(row.ProtoReflect()); err != nil {
		return false, w.fail(in(err, "row"))
	}
	if err := checkRow(len(w.columns), values); err != nil {
		return false, w.fail(in(err, "row"))
	}
	size := marshalOptions.Size(row)
	encodedSize := protowire.SizeTag(rowsField) + protowire.SizeBytes(size)
	if w.batch.field == 0 || w.batch.rowsSize()+encodedSize > min(batchSize, w.partSize) {
		if err := w.flush(); err != nil {
			return false, err
		}
		if w.size >= uint64(w.partSize) {
			return false, nil
		}
		b, err := newBatch(batchesField, s4qlpb.UpsertRows_builder{Table: &w.table, Columns: w.columns}.Build())
		if err != nil {
			return false, w.fail(err)
		}
		if n := len(b.buf) - headroom + encodedSize; n > MaxRecordSize {
			return false, w.fail(refuse(ErrMalformed, "a batch of this row alone is %v bytes, above the limit of %v", n, MaxRecordSize))
		}
		w.batch = b
	}
	if err := w.batch.append(rowsField, row, size); err != nil {
		return false, w.fail(err)
	}
	w.rows++
	return true, nil
}

// Close the part: write the batch that is not written yet, and give what the head of the snapshot says of
// the part. It does not close the underlying writer. A part without rows is an error. After Close, every
// call returns an error.
func (w *SnapshotPartWriter) Close() (*s4qlpb.SnapshotPartRef, error) {
	if w.err != nil {
		return nil, w.err
	}
	if w.rows == 0 {
		return nil, w.fail(refuse(ErrMalformed, "a part of a snapshot has no rows"))
	}
	if err := w.flush(); err != nil {
		return nil, err
	}
	w.err = errors.New("writer of a snapshot part is closed")
	return s4qlpb.SnapshotPartRef_builder{Name: w.hash.Sum(nil), Rows: new(w.rows), Bytes: new(w.size)}.Build(), nil
}

// flush the batch, if there is one, as a record of the part, whose tag and length go into the headroom.
func (w *SnapshotPartWriter) flush() error {
	if w.batch.field == 0 {
		return nil
	}
	head := protowire.AppendTag(nil, batchesField, protowire.BytesType)
	head = protowire.AppendVarint(head, uint64(len(w.batch.buf)-headroom))
	record := w.batch.buf[headroom-len(head):]
	copy(record, head)
	w.batch = batch{}
	if _, err := w.w.Write(record); err != nil {
		return w.fail(err)
	}
	w.hash.Write(record)
	w.size += uint64(len(record))
	return nil
}

func (w *SnapshotPartWriter) fail(err error) error {
	w.err = err
	return err
}

// SnapshotPartReader of one part of a snapshot, which reads it as a stream, one batch at a time, so that it
// never holds the part in memory.
//
// It refuses what a [CommitReader] refuses in an upsert rows and in the bytes around it, a batch of another
// table, a batch that does not list every column in the order of the table, and a part with another number
// of rows or bytes than the head says. As with a [CommitReader], nothing that it has handed out can be
// trusted until [SnapshotPartReader.Next] has reported the end with [io.EOF], and a refusal before the end
// is reported only if the bytes match the name. After an error, it returns the same error from every call.
type SnapshotPartReader struct {
	recordReader

	table   string
	columns int
	ref     *s4qlpb.SnapshotPartRef
	rows    uint64
}

// NewSnapshotPartReader of the part that the head of a snapshot, which [ReadSnapshot] has accepted, names
// with ref for the table ct, from r. It reads nothing until the first call of
// [SnapshotPartReader.Next].
func NewSnapshotPartReader(r io.Reader, ct *s4qlpb.CreateTable, ref *s4qlpb.SnapshotPartRef) *SnapshotPartReader {
	return &SnapshotPartReader{
		recordReader: newRecordReader(r, Name(ref.GetName()), "snapshot part", batchesField),
		table:        ct.GetTable(),
		columns:      len(ct.GetColumns()),
		ref:          ref,
	}
}

// Next batch of rows of the part. At the end of the part, if its bytes match its name, it returns
// [io.EOF].
func (r *SnapshotPartReader) Next() (*s4qlpb.UpsertRows, error) {
	if r.err != nil {
		return nil, r.err
	}
	_, b, err := r.readRecord()
	switch {
	case errors.Is(err, io.EOF):
		if Name(r.hash.Sum(nil)) != r.name {
			r.err = r.nameMismatch()
			return nil, r.err
		}
		if r.rows != r.ref.GetRows() || r.source.n != r.ref.GetBytes() {
			return nil, r.fail(refuse(ErrMalformed, "has %v rows in %v bytes, and the snapshot says %v rows in %v bytes", r.rows, r.source.n, r.ref.GetRows(), r.ref.GetBytes()))
		}
		r.err = io.EOF
		return nil, io.EOF
	case err != nil:
		return nil, r.fail(err)
	}
	path := fmt.Sprintf("record %v", r.records)
	ur := &s4qlpb.UpsertRows{}
	if err := unmarshalOptions.Unmarshal(b, ur); err != nil {
		return nil, r.fail(fmt.Errorf("%w: %v: %v", ErrMalformed, path, err))
	}
	if err := r.check(ur); err != nil {
		return nil, r.fail(in(err, path))
	}
	r.rows += uint64(len(ur.GetRows()))
	return ur, nil
}

// check that the batch is one of the part.
func (r *SnapshotPartReader) check(ur *s4qlpb.UpsertRows) error {
	if err := checkKnown(ur.ProtoReflect()); err != nil {
		return err
	}
	if err := checkUpsertRows(ur); err != nil {
		return err
	}
	if ur.GetTable() != r.table {
		return in(refuse(ErrMalformed, "is %q, in a part of the table %q", ur.GetTable(), r.table), "table")
	}
	if len(ur.GetColumns()) != r.columns {
		return in(refuse(ErrMalformed, "lists %v of the %v columns of the table %q", len(ur.GetColumns()), r.columns, r.table), "columns")
	}
	for i, position := range ur.GetColumns() {
		if position != uint32(i) {
			return inElement(refuse(ErrMalformed, "is column %v, where a snapshot has the columns in the order of the table", position), "columns", i)
		}
	}
	return nil
}
