package core_test

import (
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
)

// spoolFaults makes reads and writes of the spool files of an instance fail on demand. Each failure
// is an I/O error of the operating system, [syscall.EIO]. Whether a read or a write fails depends
// only on the reads or the writes before it, and not on time.
type spoolFaults struct {
	mu sync.Mutex
	// reads that are still to fail, by the kind of spool file: "commit" or "annotations".
	reads map[string]int
	// writes is the number of writes to go, of any kind of spool file, before one fails, and -1 for
	// none.
	writes int
	// failed is the number of reads and writes that failed.
	failed int
}

// failSpools of the instance that is opened with the options o, from when [spoolFaults.failReads]
// arms them.
func failSpools(o *core.Options) *spoolFaults {
	f := &spoolFaults{reads: map[string]int{}, writes: -1}
	o.WrapSpools(func(kind string, file *os.File) core.SpoolFile {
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

// failWrite makes the write after the next ones fail, of a spool file of any kind, and no write
// after it: after is the number of writes that succeed first. A negative after makes no write fail.
func (f *spoolFaults) failWrite(after int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = max(after, -1)
}

// disarm the reads and the write that are still to fail.
func (f *spoolFaults) disarm() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.reads)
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
	f.reads[kind]--
	f.failed++
	return true
}

// failWriteNow reports whether a write of a spool file fails, and counts it if it does.
func (f *spoolFaults) failWriteNow() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	return s.f.Read(p)
}

func (s *faultySpool) Write(p []byte) (int, error) {
	if s.faults.failWriteNow() {
		return 0, &fs.PathError{Op: "write", Path: s.kind + " spool", Err: syscall.EIO}
	}
	return s.f.Write(p)
}

func (s *faultySpool) Seek(offset int64, whence int) (int64, error) {
	return s.f.Seek(offset, whence)
}

func (s *faultySpool) Close() error {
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
