package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// ReadSpool orders a statement's rows on its own connection. Put every row
// before the first Next. The owner must close it, also on early return.
type ReadSpool struct {
	d           *DB
	path        string
	c           *sqlite.Conn
	put, next   *sqlite.Stmt
	scan        string
	keys        int
	rows, bytes int64
}

// MaxSpoolKeys allows two columns per term, a sequence number, and the
// result row, under SQLite's limit of 2000 columns.
const MaxSpoolKeys = 999

func (d *DB) readPrefix() string {
	return filepath.Base(d.path) + "-read-"
}

// removeReadSpools left by a crash. Only one instance owns a cache directory.
func (d *DB) removeReadSpools() error {
	entries, err := os.ReadDir(d.spoolDir())
	if err != nil {
		return err
	}
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), d.readPrefix())
		if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" || !e.Type().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(d.spoolDir(), e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// NewReadSpool opens a private file alongside the cache. Each true entry
// orders the corresponding key descending. Equal keys keep insertion order.
func (d *DB) NewReadSpool(ctx context.Context, descending []bool) (*ReadSpool, error) {
	if len(descending) > MaxSpoolKeys {
		return nil, invalidf("too many sort keys")
	}
	if err := d.Err(); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(d.spoolDir(), d.readPrefix()+"*")
	if err != nil {
		return nil, d.spoolError(ctx, err)
	}
	s := &ReadSpool{d: d, path: f.Name(), keys: len(descending)}
	info, err := os.Stat(d.path)
	if err == nil {
		err = f.Chmod(info.Mode().Perm())
	}
	if err = errors.Join(err, f.Close()); err == nil {
		s.c, err = sqlite.OpenExistingVFS(s.path, d.options.VFS)
	}
	if err == nil {
		err = s.setup(descending)
	}
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	return s, nil
}

func (s *ReadSpool) setup(descending []bool) error {
	// A failed statement discards the entire file. It never needs recovery.
	for _, q := range []string{"pragma journal_mode = off", "pragma synchronous = off", "begin"} {
		if err := s.c.Exec(q); err != nil {
			return err
		}
	}
	var cols, order []string
	for i, desc := range descending {
		// A WITHOUT ROWID key cannot hold NULL. A presence bit puts NULL
		// before every other class, and ANY preserves the storage class.
		dir := ""
		if desc {
			dir = " desc"
		}
		cols = append(cols, fmt.Sprintf("p%d integer,k%d any", i, i))
		order = append(order, fmt.Sprintf("p%d%s,k%d%s", i, dir, i, dir))
	}
	cols = append(cols, "seq integer,body blob")
	by := strings.Join(append(order, "seq"), ",")
	if err := s.c.Exec("create table spool(" + strings.Join(cols, ",") + ",primary key(" + by + ")) strict, without rowid"); err != nil {
		return err
	}
	// SQLite cannot match more than 63 ORDER BY terms against an
	// index. The only possible scan of this private WITHOUT ROWID
	// table is its primary B-tree. Request its forward direction
	// with a prefix for wide keys so the sorter never runs.
	if len(order) > 31 {
		by = strings.Join(order[:31], ",")
	}
	s.scan = "select body from spool order by " + by
	var err error
	s.put, err = s.c.Prepare("insert into spool values (" + strings.Repeat("?,", 2*s.keys+1) + "?)")
	return err
}

// Rows accepted by the spool.
func (s *ReadSpool) Rows() int64 { return s.rows }

// Bytes accepted by the spool. Each key takes one presence byte and
// its text or blob length, or eight bytes for numbers and NULL. Each
// row adds its eight-byte sequence number and its encoded payload.
func (s *ReadSpool) Bytes() int64 { return s.bytes }

// Put a row in the spool. A row over the limit fails with [ErrSpoolLimit]
// and leaves the transaction alone.
func (s *ReadSpool) Put(ctx context.Context, key, row []*s4qlpb.Value) error {
	if err := s.d.Err(); err != nil {
		return err
	}
	if len(key) != s.keys || s.put == nil {
		return invalidf("invalid read spool insert")
	}
	body := s4qlpb.Row_builder{Values: row}.Build()
	n := 8 + int64(proto.Size(body))
	args := make([]any, 0, len(key)*2+1)
	for _, v := range key {
		n++
		switch {
		case v.HasText():
			n += int64(len(v.GetText()))
		case v.HasBlob():
			n += int64(len(v.GetBlob()))
		default:
			n += 8
		}
		if v.HasNull() {
			args = append(args, int64(0), int64(0))
		} else {
			args = append(args, int64(1), v)
		}
	}
	if n > s.d.options.SpoolLimit-s.bytes {
		if err := s.Close(ctx); err != nil {
			return err
		}
		return fmt.Errorf("%w (%d bytes)", ErrSpoolLimit, s.d.options.SpoolLimit)
	}
	data, err := proto.Marshal(body)
	if err == nil {
		err = bind(s.put, append(args, s.rows)...)
	}
	if err == nil {
		err = s.put.BindBlob(2*s.keys+2, data)
	}
	if err == nil {
		_, err = s.put.Step()
	}
	if err == nil {
		err = s.put.Reset()
	}
	if err != nil {
		return s.fail(ctx, err)
	}
	s.rows++
	s.bytes += n
	return nil
}

// Next gives one row, or nil at the end.
func (s *ReadSpool) Next(ctx context.Context) ([]*s4qlpb.Value, error) {
	if err := s.d.Err(); err != nil {
		return nil, err
	}
	if s.put != nil {
		err := s.put.Finalize()
		s.put = nil
		if err == nil {
			err = s.c.Exec("commit")
		}
		if err == nil {
			err = s.c.Exec("pragma shrink_memory")
		}
		if err == nil {
			s.next, err = s.c.Prepare(s.scan)
		}
		if err != nil {
			return nil, s.fail(ctx, err)
		}
	}
	if s.next == nil {
		return nil, nil
	}
	ok, err := s.next.Step()
	if err != nil {
		return nil, s.fail(ctx, err)
	}
	if !ok {
		return nil, s.Close(ctx)
	}
	var row s4qlpb.Row
	if err := proto.Unmarshal(s.next.ColumnBlob(0), &row); err != nil {
		return nil, s.fail(ctx, err)
	}
	if row.GetValues() == nil {
		return []*s4qlpb.Value{}, nil
	}
	return row.GetValues(), nil
}

func (s *ReadSpool) fail(ctx context.Context, err error) error {
	err = s.d.spoolError(ctx, err)
	_ = s.Close(ctx)
	return err
}

// Close the connection and remove the file, also after a partial scan.
func (s *ReadSpool) Close(ctx context.Context) error {
	if s.path == "" {
		return nil
	}
	var err error
	if s.put != nil {
		err = s.put.Finalize()
		s.put = nil
	}
	if s.next != nil {
		err = errors.Join(err, s.next.Finalize())
		s.next = nil
	}
	if s.c != nil {
		err = errors.Join(err, s.c.Close())
	}
	err = errors.Join(err, os.Remove(s.path))
	s.path = ""
	if err != nil {
		return s.d.spoolError(ctx, err)
	}
	return nil
}
