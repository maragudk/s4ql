package coretest

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/store"
)

// SnapshotObjects are the objects of snapshots, by their names.
type SnapshotObjects map[format.Name][]byte

// Write a snapshot of the state that the read transaction sees, as [WriteSnapshot] does, and keep its
// objects. An object that is there already is written again.
func (o SnapshotObjects) Write(ctx context.Context, r *core.ReadTx, partSize int) (format.Name, error) {
	return WriteSnapshot(ctx, r, partSize, func(name format.Name, size int64, body io.Reader) error {
		b, err := io.ReadAll(body)
		if err != nil {
			return err
		}
		if int64(len(b)) != size {
			return fmt.Errorf("the object %v is %v bytes, and is handed over as %v", name, len(b), size)
		}
		o[name] = b
		return nil
	})
}

// Get the object with the given name, or fail with [store.ErrNotFound].
func (o SnapshotObjects) Get(_ context.Context, name format.Name) (io.ReadCloser, error) {
	b, ok := o[name]
	if !ok {
		return nil, fmt.Errorf("the object %v: %w", name, store.ErrNotFound)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// DecodedSnapshot is what the objects of a snapshot say.
type DecodedSnapshot struct {
	Commit            format.Name
	Commits, LogBytes uint64
	Tables            []DecodedTable
}

// DecodedTable is a table of a [DecodedSnapshot].
type DecodedTable struct {
	Create  *s4qlpb.CreateTable
	Indexes []*s4qlpb.CreateIndex
	Rows    [][]*s4qlpb.Value
	// Parts is the number of the parts that hold the rows.
	Parts int
}

// Decode the snapshot whose head has the given name. It is a second reading of the format, for tests to
// compare with the one of the package format, and with what a snapshot is loaded into: it takes the
// objects for the messages that they are, and shares no code with the writer, the reader, or the load. It
// fails for anything that a writer does not do: a name that is not the checksum of the bytes, counts that
// are not those of the rows and the bytes, a batch without every column in the order of the table,
// a NULL in a primary key, and rows that are not in the order of their keys. The tables are in the order in
// which they were created.
func (o SnapshotObjects) Decode(name format.Name) (*DecodedSnapshot, error) {
	head := &s4qlpb.Snapshot{}
	if err := o.unmarshal(name[:], head); err != nil {
		return nil, err
	}
	h := head.GetHeader()
	if !h.HasVersion() || h.GetVersion() != 0 || len(h.GetCommit()) != sha256.Size {
		return nil, fmt.Errorf("the header is %v", h)
	}
	s := &DecodedSnapshot{Commit: format.Name(h.GetCommit()), Commits: h.GetCommits(), LogBytes: h.GetLogBytes()}
	for _, st := range head.GetTables() {
		t := DecodedTable{Create: st.GetTable(), Indexes: st.GetIndexes(), Parts: len(st.GetParts())}
		for j, ref := range st.GetParts() {
			rows, err := o.part(t.Create, ref)
			if err != nil {
				return nil, fmt.Errorf("the table %q: part %v: %w", t.Create.GetTable(), j, err)
			}
			t.Rows = append(t.Rows, rows...)
		}
		if uint64(len(t.Rows)) != st.GetRows() {
			return nil, fmt.Errorf("the table %q has %v rows, and its parts %v", t.Create.GetTable(), st.GetRows(), len(t.Rows))
		}
		for j := range t.Rows[min(1, len(t.Rows)):] {
			if CompareKeys(t.Create, t.Rows[j], t.Rows[j+1]) >= 0 {
				return nil, fmt.Errorf("the table %q: row %v is not after the one before it in the order of the key", t.Create.GetTable(), j+1)
			}
		}
		s.Tables = append(s.Tables, t)
	}
	return s, nil
}

// part that ref names, of the table ct.
func (o SnapshotObjects) part(ct *s4qlpb.CreateTable, ref *s4qlpb.SnapshotPartRef) ([][]*s4qlpb.Value, error) {
	part := &s4qlpb.SnapshotPart{}
	if err := o.unmarshal(ref.GetName(), part); err != nil {
		return nil, err
	}
	if size := len(o[format.Name(ref.GetName())]); uint64(size) != ref.GetBytes() {
		return nil, fmt.Errorf("it is %v bytes, and the head says %v", size, ref.GetBytes())
	}
	var rows [][]*s4qlpb.Value
	for i, ur := range part.GetBatches() {
		if ur.GetTable() != ct.GetTable() || len(ur.GetColumns()) != len(ct.GetColumns()) {
			return nil, fmt.Errorf("batch %v is of %v columns of %q", i, len(ur.GetColumns()), ur.GetTable())
		}
		for j, position := range ur.GetColumns() {
			if int(position) != j {
				return nil, fmt.Errorf("batch %v has column %v in the place %v", i, position, j)
			}
		}
		for _, row := range ur.GetRows() {
			if len(row.GetValues()) != len(ct.GetColumns()) {
				return nil, fmt.Errorf("batch %v has a row of %v values", i, len(row.GetValues()))
			}
			// A snapshot that lost its read transaction can have rows of a
			// later table with the same name and width but a different key.
			for _, position := range ct.GetPrimaryKey() {
				if row.GetValues()[position].HasNull() {
					return nil, fmt.Errorf("batch %v has a row with NULL in primary key column %q", i, ct.GetColumns()[position].GetName())
				}
			}
			rows = append(rows, row.GetValues())
		}
	}
	if len(rows) == 0 || uint64(len(rows)) != ref.GetRows() {
		return nil, fmt.Errorf("it has %v rows, and the head says %v", len(rows), ref.GetRows())
	}
	return rows, nil
}

// unmarshal the object with the given name into m.
func (o SnapshotObjects) unmarshal(name []byte, m proto.Message) error {
	if len(name) != sha256.Size {
		return fmt.Errorf("a name of %v bytes", len(name))
	}
	b, ok := o[format.Name(name)]
	if !ok {
		return fmt.Errorf("the object %x is not there", name)
	}
	if sum := sha256.Sum256(b); !bytes.Equal(sum[:], name) {
		return fmt.Errorf("the object %x has the checksum %x", name, sum)
	}
	return proto.Unmarshal(b, m)
}

// CompareKeys of two rows of the table in the order of its primary key: numbers by their value, and text and
// blobs byte by byte.
func CompareKeys(ct *s4qlpb.CreateTable, a, b []*s4qlpb.Value) int {
	for _, position := range ct.GetPrimaryKey() {
		x, y := a[position], b[position]
		c := cmp.Or(
			cmp.Compare(x.GetInteger(), y.GetInteger()),
			cmp.Compare(x.GetReal(), y.GetReal()),
			strings.Compare(x.GetText(), y.GetText()),
			bytes.Compare(x.GetBlob(), y.GetBlob()),
		)
		if c != 0 {
			return c
		}
	}
	return 0
}
