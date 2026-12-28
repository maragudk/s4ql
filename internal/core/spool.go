package core

import (
	"bufio"
	"bytes"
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

// spool holds what a transaction writes and then reads, in a local file if it is long, so that it is never in
// memory at once: the commit object, whose key in the store is its checksum and so is known only
// when it is complete, the annotations, which a commit object holds after all its changes, and a part of
// a snapshot, whose name is its checksum too. A
// [walkSpool] is one too, for a catch-up. The file has no name once it is open, so it is gone when
// it is closed, and when the process ends.
//
// What a transaction spools stays in memory up to [spoolMemory] bytes, and has no file until it is more,
// since creating a file takes longer than the rest of a small write.
type spool struct {
	// d and kind are those of [spool.open], which creates the file.
	d    *DB
	kind string
	// limit is the number of bytes that the spool holds in memory.
	limit int
	// memory is what was written while the spool has no file, and r reads it again.
	memory []byte
	r      *bytes.Reader
	// f is nil while the spool has no file.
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

// spoolMemory is the number of bytes that a spool of a transaction holds in memory before it goes to a file.
// A transaction has two, of its commit object and of its annotations.
const spoolMemory = 64 << 10

// newSpool of a transaction, of the kind "commit" or "annotations", which has no file yet.
func (d *DB) newSpool(kind string) (*spool, error) {
	if d.options.local.spool != nil {
		// The files are wrapped so that they fail, so there is one from the start.
		return d.newSpoolFile(kind)
	}
	limit := spoolMemory
	if n := d.options.local.memory; n != nil {
		limit = *n
	}
	return &spool{d: d, kind: kind, limit: limit}, nil
}

// newSpoolFile is a spool of the given kind, "commit", "annotations", "walk", or "snapshot", that has its
// file from the start.
func (d *DB) newSpoolFile(kind string) (*spool, error) {
	s := &spool{d: d, kind: kind}
	if err := s.open(); err != nil {
		return nil, err
	}
	return s, nil
}

// open the file of the spool, next to the cache.
func (s *spool) open() error {
	d := s.d
	f, err := os.CreateTemp(d.spoolDir(), d.spoolPattern())
	if err != nil {
		return err
	}
	// The sweep of another instance that opens the same cache may remove the file first.
	if err := os.Remove(f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = f.Close()
		return err
	}
	s.f = f
	if wrap := d.options.local.spool; wrap != nil {
		s.f = (*wrap)(s.kind, f)
	}
	s.w = bufio.NewWriterSize(s.f, 64<<10)
	return nil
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

// Write to memory, or to the file through a buffer.
func (s *spool) Write(p []byte) (int, error) {
	if s.f == nil && len(s.memory)+len(p) <= s.limit {
		s.memory = append(s.memory, p...)
		s.size += int64(len(p))
		return len(p), nil
	}
	if s.f == nil {
		if err := s.open(); err != nil {
			return 0, err
		}
		if _, err := s.w.Write(s.memory); err != nil {
			return 0, err
		}
		s.memory = nil
	}
	n, err := s.w.Write(p)
	s.size += int64(n)
	return n, err
}

// flush writes what is buffered to the file, if there is one.
func (s *spool) flush() error {
	if s.f == nil {
		return nil
	}
	return s.w.Flush()
}

// rewind writes what is buffered and moves to the start, to read what was written.
func (s *spool) rewind() error {
	if err := s.flush(); err != nil {
		return err
	}
	if s.f == nil {
		s.r = bytes.NewReader(s.memory)
		return nil
	}
	_, err := s.f.Seek(0, io.SeekStart)
	return err
}

// Read what was written, after [spool.rewind].
func (s *spool) Read(p []byte) (int, error) {
	if s.f == nil {
		return s.r.Read(p)
	}
	return s.f.Read(p)
}

// Seek in what was written, after [spool.rewind].
func (s *spool) Seek(offset int64, whence int) (int64, error) {
	if s.f == nil {
		return s.r.Seek(offset, whence)
	}
	return s.f.Seek(offset, whence)
}

// close the file, which deletes it.
func (s *spool) close() {
	if s != nil && s.f != nil {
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
	r := bufio.NewReaderSize(s, int(min(s.size, 64<<10)))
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
