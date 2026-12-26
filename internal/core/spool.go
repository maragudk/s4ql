package core

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/s4qlpb"
)

// spool is a local file that a transaction writes and then reads, so that what it holds is never in
// memory at once: the commit object, whose key in the store is its checksum and so is known only
// when it is complete, the annotations, which a commit object holds after all its changes, and a part of
// a snapshot, whose name is its checksum too. A
// [walkSpool] is one too, for a catch-up. The file has no name once it is open, so it is gone when
// it is closed, and when the process ends.
type spool struct {
	f spoolFile
	w *bufio.Writer
	// size is the number of bytes written.
	size int64
}

// spoolFile is the file of a spool: an [*os.File], or a wrapper of one that a test makes fail.
type spoolFile interface {
	io.ReadWriteSeeker
	io.Closer
}

// newSpool file of the given kind, "commit", "annotations", "walk", or "snapshot", next
// to the cache.
func (d *DB) newSpool(kind string) (*spool, error) {
	f, err := os.CreateTemp(d.spoolDir(), d.spoolPattern())
	if err != nil {
		return nil, err
	}
	// The sweep of another instance that opens the same cache may remove the file first.
	if err := os.Remove(f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = f.Close()
		return nil, err
	}
	var file spoolFile = f
	if wrap := d.options.local.spool; wrap != nil {
		file = (*wrap)(kind, f)
	}
	return &spool{f: file, w: bufio.NewWriterSize(file, 64<<10)}, nil
}

// removeSpools left by a crash between the creation of a spool file and its removal from the directory. Only an
// empty file can be left then.
func (d *DB) removeSpools() error {
	dir, err := os.Open(d.spoolDir())
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	prefix := strings.TrimSuffix(d.spoolPattern(), "*")
	for {
		names, err := dir.Readdirnames(128)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			suffix, ok := strings.CutPrefix(name, prefix)
			if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
				continue
			}
			path := filepath.Join(dir.Name(), name)
			info, err := os.Lstat(path)
			if err == nil && info.Mode().IsRegular() && info.Size() == 0 {
				err = os.Remove(path)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
}

// Write to the file, through a buffer.
func (s *spool) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	s.size += int64(n)
	return n, err
}

// rewind writes what is buffered and moves to the start of the file, to read it.
func (s *spool) rewind() error {
	if err := s.w.Flush(); err != nil {
		return err
	}
	_, err := s.f.Seek(0, io.SeekStart)
	return err
}

// close the file, which deletes it.
func (s *spool) close() {
	if s != nil {
		_ = s.f.Close()
	}
}

// writeAnnotation to the spool, after its length.
func (s *spool) writeAnnotation(a *s4qlpb.Annotation) error {
	data, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	if _, err := s.Write(binary.AppendUvarint(nil, uint64(len(data)))); err != nil {
		return err
	}
	_, err = s.Write(data)
	return err
}

// annotations of the spool, in the order in which they were written. It rewinds the spool first.
func (s *spool) annotations(each func(a *s4qlpb.Annotation) error) error {
	if err := s.rewind(); err != nil {
		return err
	}
	r := bufio.NewReaderSize(s.f, 64<<10)
	for {
		size, err := binary.ReadUvarint(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return fmt.Errorf("an annotation of %v bytes: %w", size, err)
		}
		a := &s4qlpb.Annotation{}
		if err := proto.Unmarshal(data, a); err != nil {
			return err
		}
		if err := each(a); err != nil {
			return err
		}
	}
}
