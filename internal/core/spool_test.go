package core_test

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
)

// spoolFaults makes reads and writes of the spool files of an instance fail on demand. Each failure
// is an I/O error of the operating system, [syscall.EIO]. Whether a read or a write fails depends
// only on the reads or the writes before it, and not on time.
type spoolFaults struct {
	mu sync.Mutex
	// reads that are still to fail, by the kind of spool file: "commit", "annotations", or "walk".
	reads map[string]int
	// passes are the reads that succeed before them, by the kind too.
	passes map[string]int
	// writes is the number of writes to go, of any kind of spool file, before one fails, and -1 for
	// none.
	writes int
	// writeErr is the error of the write that fails, or [syscall.EIO] if it is nil.
	writeErr error
	// writeKind is the kind of the spool files whose writes count towards writes, or "" for all.
	writeKind string
	// full reports whether a write to a spool file of the kind finds the disk full, if it is not nil.
	// Such a write is not one of the failures.
	full func(kind string) bool
	// damage reports whether a read of a spool file of the kind gives another byte than was written,
	// if it is not nil.
	damage func(kind string) bool
	// open is the number of files that are open, by their kind.
	open map[string]int
	// failed is the number of reads and writes that failed.
	failed int
}

// failSpools of the instance that is opened with the options o, from when [spoolFaults.failReads]
// arms them.
func failSpools(o *core.Options) *spoolFaults {
	f := &spoolFaults{reads: map[string]int{}, passes: map[string]int{}, writes: -1, open: map[string]int{}}
	o.WrapSpools(func(kind string, file *os.File) core.SpoolFile {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.open[kind]++
		return &faultySpool{f: file, kind: kind, faults: f}
	})
	return f
}

// failReads makes the next reads of a spool file of the kind fail, as many as times.
func (f *spoolFaults) failReads(kind string, times int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[kind] += times
}

// failReadAfter makes a read of a spool file of the kind fail after the next ones, as many as after,
// have succeeded.
func (f *spoolFaults) failReadAfter(kind string, after int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads[kind], f.passes[kind] = 1, after
}

// failWrite makes the write after the next ones fail, of a spool file of any kind, and no write
// after it: after is the number of writes that succeed first. A negative after makes no write fail.
func (f *spoolFaults) failWrite(after int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes, f.writeKind = max(after, -1), ""
}

// failWriteOf is failWrite for the spool files of one kind.
func (f *spoolFaults) failWriteOf(kind string, after int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes, f.writeKind = after, kind
}

// failWriteOfTx is failWrite for the spool files of transactions, of the kinds commit and
// annotations.
func (f *spoolFaults) failWriteOfTx(after int) {
	f.failWriteOf("tx", after)
}

// left is the number of spool files of the kind that are open.
func (f *spoolFaults) left(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open[kind]
}

// disarm the reads and the write that are still to fail.
func (f *spoolFaults) disarm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.reads)
	clear(f.passes)
	f.writes = -1
}

// failures so far.
func (f *spoolFaults) failures() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

// failRead reports whether a read of a spool file of the kind fails, and counts it if it does.
func (f *spoolFaults) failRead(kind string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads[kind] == 0 {
		return false
	}
	if f.passes[kind] > 0 {
		f.passes[kind]--
		return false
	}
	f.reads[kind]--
	f.failed++
	return true
}

// failWriteNow reports whether a write of a spool file of the kind fails, and counts it if it does.
func (f *spoolFaults) failWriteNow(kind string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.writeKind {
	case "", kind:
	case "tx":
		if kind == "walk" {
			return false
		}
	default:
		return false
	}
	if f.writes < 0 {
		return false
	}
	if f.writes > 0 {
		f.writes--
		return false
	}
	f.writes = -1
	f.failed++
	return true
}

// faultySpool is a spool file whose reads and writes fail when its faults say so. It does not embed the file,
// so that no method of the file, such as ReadFrom or WriteTo, goes around the faults. The error of a
// failure names the file by its kind, and not by its name, which is random, so that a simulation
// that fails a spool file replays with the same trace.
type faultySpool struct {
	f      *os.File
	kind   string
	faults *spoolFaults
}

func (s *faultySpool) Read(p []byte) (int, error) {
	if s.faults.failRead(s.kind) {
		return 0, &fs.PathError{Op: "read", Path: s.kind + " spool", Err: syscall.EIO}
	}
	n, err := s.f.Read(p)
	if n > 0 && s.faults.damage != nil && s.faults.damage(s.kind) {
		p[n/2] ^= 0x40
	}
	return n, err
}

func (s *faultySpool) Write(p []byte) (int, error) {
	if s.faults.full != nil && s.faults.full(s.kind) {
		return 0, &fs.PathError{Op: "write", Path: s.kind + " spool", Err: syscall.ENOSPC}
	}
	if s.faults.failWriteNow(s.kind) {
		return 0, &fs.PathError{Op: "write", Path: s.kind + " spool", Err: cmp.Or[error](s.faults.writeErr, syscall.EIO)}
	}
	return s.f.Write(p)
}

func (s *faultySpool) Seek(offset int64, whence int) (int64, error) {
	return s.f.Seek(offset, whence)
}

func (s *faultySpool) Close() error {
	s.faults.mu.Lock()
	s.faults.open[s.kind]--
	s.faults.mu.Unlock()
	return s.f.Close()
}

func TestSpool(t *testing.T) {
	t.Run("should keep no spool file under a name, neither while a transaction is open nor after its commit", func(t *testing.T) {
		w := newWorld(t)
		d := w.serve(t, "a", core.Options{})

		// names in the directory of the cache, other than the cache's own files.
		names := func() []string {
			t.Helper()
			entries, err := os.ReadDir(w.dir)
			is.NotError(t, err)
			var others []string
			for _, e := range entries {
				if !slices.Contains([]string{"a.db", "a.db-wal", "a.db-shm"}, e.Name()) {
					others = append(others, e.Name())
				}
			}
			return others
		}

		tx, err := d.Begin(t.Context())
		is.NotError(t, err)
		create("t1", 1, "k")(t, tx)
		note("insert")(t, tx)
		is.EqualSlice(t, nil, names())
		is.NotError(t, tx.Commit(t.Context()))
		is.EqualSlice(t, nil, names())
	})

	t.Run("should remove an empty spool file that a crash left when it opens the cache, and no other file", func(t *testing.T) {
		w := newWorld(t)
		write := func(name, content string) {
			t.Helper()
			is.NotError(t, os.WriteFile(filepath.Join(w.dir, name), []byte(content), 0o600))
		}
		write("a.db-spool-123456789", "")
		write("a.db-spool-0", "")
		others := []string{"a.db-spool-", "a.db-spool-12x", "a.db-spool-1.txt", "a.db-spools", "b.db-spool-123456789"}
		for _, name := range others {
			write(name, "")
		}
		write("a.db-spool-77", "mine")
		is.NotError(t, os.Mkdir(filepath.Join(w.dir, "a.db-spool-88"), 0o700))
		others = append(others, "a.db-spool-77", "a.db-spool-88")

		is.NotError(t, w.serve(t, "a", core.Options{}).Close(t.Context()))
		entries, err := os.ReadDir(w.dir)
		is.NotError(t, err)
		var names []string
		for _, e := range entries {
			if strings.Contains(e.Name(), "spool") {
				names = append(names, e.Name())
			}
		}
		slices.Sort(others)
		is.EqualSlice(t, others, names)
	})
}

func TestDB_newSpool(t *testing.T) {
	const memory = core.SpoolMemory

	for _, sizes := range [][]int{{}, {0}, {1}, {memory}, {memory - 1, 1}, {memory, 1}, {memory + 1}, {memory / 2, memory, 3 * memory}} {
		t.Run(fmt.Sprint("should give back what was written, twice, in writes of ", sizes, " bytes, with a file only beyond its memory"), func(t *testing.T) {
			d := newWorld(t).serve(t, "a", core.Options{})
			sp, err := d.NewSpool("commit")
			is.NotError(t, err)
			defer sp.Close()
			var expected []byte
			for i, size := range sizes {
				p := bytes.Repeat([]byte{byte('a' + i)}, size)
				n, err := sp.Write(p)
				is.NotError(t, err)
				is.Equal(t, size, n)
				expected = append(expected, p...)
			}
			for range 2 {
				is.NotError(t, sp.Rewind())
				got, err := io.ReadAll(sp)
				is.NotError(t, err)
				is.True(t, bytes.Equal(expected, got))
			}
			is.Equal(t, int64(len(expected)), sp.Size())
			is.Equal(t, len(expected) > memory, sp.HasFile())
		})
	}

	t.Run("should commit the same from memory, from a file, and from memory that moves to a file", func(t *testing.T) {
		var first string
		// files is whether the spool of each draw has a file after a write of 150 bytes, and after another.
		for draw, files := range [][]bool{{false, false}, {true, true}, {false, true}} {
			w := newWorld(t)
			d := w.serve(t, "a", coretest.SpoolMemoryOf(core.Options{}, uint64(draw)))
			sp, err := d.NewSpool("commit")
			is.NotError(t, err)
			for _, file := range files {
				_, err = sp.Write(make([]byte, 150))
				is.NotError(t, err)
				is.Equal(t, file, sp.HasFile())
			}
			sp.Close()

			steps := []step{create("t1", 1, "k", "v"), note("create")}
			for k := range 40 {
				steps = append(steps, upsert("t1", k, 10*k), note(fmt.Sprint("insert ", k)))
			}
			transact(t, d, steps...)
			got := fmt.Sprint(w.commits(t))
			if draw == 0 {
				first = got
			}
			is.Equal(t, first, got)
		}
	})
}
