// Package clockvfs is an SQLite VFS whose clock a test sets. It wraps SQLite's default VFS and
// passes every method on to it but the two that give the current time, which give the time that
// [VFS.Set] set. SQLite reads the time for 'now' of its date and time functions from the VFS of
// the connection, at the first call that needs it in each step of a statement, so a connection that
// is opened through the VFS sees 'now' as the time that the test set, to the millisecond, and a
// statement whose steps run while the clock stands sees one time.
//
// The C code needs only the types of sqlite3.h, and reaches SQLite through the function pointers of
// the default VFS, so it links no second copy of SQLite. [New] wraps the default VFS of the copy of
// SQLite in [maragu.dev/s4ql/internal/sqlite], and [NewIn] that of another copy in the program,
// which a [Library] reaches.
package clockvfs

/*
#include <stdio.h>
#include <stdlib.h>

#include "../c/sqlite3.h"

// s4ql_clock is a VFS that wraps real, with the time that its clock gives.
typedef struct s4ql_clock {
	// base must come first: SQLite hands it to the methods, which cast it back.
	sqlite3_vfs base;
	sqlite3_vfs *real;
	char name[64];
	// now is the time of the clock as a Julian day number times 86,400,000, which is what
	// xCurrentTimeInt64 gives. It is read and written with atomic operations.
	sqlite3_int64 now;
} s4ql_clock;

#define S4QL_REAL(vfs) (((s4ql_clock *)(vfs))->real)

static int s4ql_open(sqlite3_vfs *vfs, sqlite3_filename name, sqlite3_file *f, int flags, int *out) {
	return S4QL_REAL(vfs)->xOpen(S4QL_REAL(vfs), name, f, flags, out);
}

static int s4ql_delete(sqlite3_vfs *vfs, const char *name, int sync) {
	return S4QL_REAL(vfs)->xDelete(S4QL_REAL(vfs), name, sync);
}

static int s4ql_access(sqlite3_vfs *vfs, const char *name, int flags, int *out) {
	return S4QL_REAL(vfs)->xAccess(S4QL_REAL(vfs), name, flags, out);
}

static int s4ql_full_pathname(sqlite3_vfs *vfs, const char *name, int n, char *out) {
	return S4QL_REAL(vfs)->xFullPathname(S4QL_REAL(vfs), name, n, out);
}

static int s4ql_randomness(sqlite3_vfs *vfs, int n, char *out) {
	return S4QL_REAL(vfs)->xRandomness(S4QL_REAL(vfs), n, out);
}

static int s4ql_sleep(sqlite3_vfs *vfs, int microseconds) {
	return S4QL_REAL(vfs)->xSleep(S4QL_REAL(vfs), microseconds);
}

static int s4ql_get_last_error(sqlite3_vfs *vfs, int n, char *out) {
	return S4QL_REAL(vfs)->xGetLastError(S4QL_REAL(vfs), n, out);
}

static int s4ql_current_time_int64(sqlite3_vfs *vfs, sqlite3_int64 *now) {
	*now = __atomic_load_n(&((s4ql_clock *)vfs)->now, __ATOMIC_SEQ_CST);
	return SQLITE_OK;
}

static int s4ql_current_time(sqlite3_vfs *vfs, double *now) {
	*now = __atomic_load_n(&((s4ql_clock *)vfs)->now, __ATOMIC_SEQ_CST) / 86400000.0;
	return SQLITE_OK;
}

// s4ql_clock_new VFS that wraps base, which has a version of 2 at the least, and is named by its
// address, with the clock at now. It returns NULL if memory runs out. The VFS has no methods of
// version 3, so SQLite looks no system call up through it. Its methods of loading a library are
// NULL, which SQLite calls only to load an extension, so a connection through the VFS must load none.
static s4ql_clock *s4ql_clock_new(sqlite3_vfs *base, sqlite3_int64 now) {
	s4ql_clock *v = calloc(1, sizeof(s4ql_clock));
	if (v == 0) {
		return 0;
	}
	v->real = base;
	v->now = now;
	snprintf(v->name, sizeof(v->name), "s4ql-clock-%p", (void *)v);
	v->base.iVersion = 2;
	v->base.szOsFile = base->szOsFile;
	v->base.mxPathname = base->mxPathname;
	v->base.zName = v->name;
	v->base.xOpen = s4ql_open;
	v->base.xDelete = s4ql_delete;
	v->base.xAccess = s4ql_access;
	v->base.xFullPathname = s4ql_full_pathname;
	v->base.xRandomness = s4ql_randomness;
	v->base.xSleep = s4ql_sleep;
	v->base.xCurrentTime = s4ql_current_time;
	v->base.xGetLastError = s4ql_get_last_error;
	v->base.xCurrentTimeInt64 = s4ql_current_time_int64;
	return v;
}

static void s4ql_clock_set(s4ql_clock *v, sqlite3_int64 now) {
	__atomic_store_n(&v->now, now, __ATOMIC_SEQ_CST);
}
*/
import "C"

import (
	"errors"
	"time"
	"unsafe"

	"maragu.dev/s4ql/internal/sqlite"
)

// VFS of SQLite's default VFS with a clock that [VFS.Set] sets. It is registered under its own name,
// and a connection uses it only when it is opened through that name, such as with [sqlite.OpenVFS]
// for a VFS of [New]. Its methods are safe for concurrent use, except [VFS.Close].
type VFS struct {
	v          *C.s4ql_clock
	unregister func(vfs unsafe.Pointer) error
}

// Library is a copy of SQLite in the program, of the version of the sqlite3.h of
// [maragu.dev/s4ql/internal/sqlite], so that its sqlite3_vfs has the same layout.
type Library struct {
	// Default gives the default VFS, an sqlite3_vfs, or nil if there is none, as sqlite3_vfs_find
	// does for no name.
	Default func() unsafe.Pointer
	// Register the VFS, an sqlite3_vfs, under its name, and not as the default VFS, as
	// sqlite3_vfs_register does.
	Register func(vfs unsafe.Pointer) error
	// Unregister the VFS that Register registered, as sqlite3_vfs_unregister does.
	Unregister func(vfs unsafe.Pointer) error
}

// New VFS of the copy of SQLite in [maragu.dev/s4ql/internal/sqlite], registered, whose clock is at
// now. [VFS.Close] frees it.
func New(now time.Time) (*VFS, error) {
	return NewIn(Library{
		Default:    func() unsafe.Pointer { return sqlite.FindVFS("") },
		Register:   sqlite.RegisterVFS,
		Unregister: sqlite.UnregisterVFS,
	}, now)
}

// NewIn is [New] in the copy of SQLite that l reaches: the VFS wraps its default VFS, and is
// registered with it.
func NewIn(l Library, now time.Time) (*VFS, error) {
	base := l.Default()
	if base == nil {
		return nil, errors.New("clockvfs: SQLite has no default VFS")
	}
	if (*C.sqlite3_vfs)(base).iVersion < 2 {
		return nil, errors.New("clockvfs: the default VFS of SQLite is older than version 2")
	}
	v := C.s4ql_clock_new((*C.sqlite3_vfs)(base), C.sqlite3_int64(JulianMillis(now)))
	if v == nil {
		return nil, errors.New("clockvfs: out of memory")
	}
	if err := l.Register(unsafe.Pointer(&v.base)); err != nil {
		C.free(unsafe.Pointer(v))
		return nil, err
	}
	return &VFS{v: v, unregister: l.Unregister}, nil
}

// JulianMillis of the time t, as SQLite's VFS for Unix gives the time of the system's clock: the
// Julian day number times 86,400,000, from the milliseconds since the Unix epoch, rounded down.
// Outside SQLite's range [-4713-11-24 12:00:00.000 UTC, 9999-12-31 23:59:59.999 UTC], it returns
// an out-of-range value (-1 below, 464269060800000 above) rather than wrapping in int64.
func JulianMillis(t time.Time) int64 {
	// The Unix epoch, 1970-01-01 00:00:00 UTC, as unixCurrentTimeInt64 of SQLite writes it.
	const (
		unixEpochSec = 24405875 * 8640
		maxJD        = 464269060799999
		maxUnixSec   = maxJD/1000 - unixEpochSec
	)
	sec := t.Unix()
	if sec < -unixEpochSec {
		return -1
	}
	if sec > maxUnixSec {
		return maxJD + 1
	}
	return unixEpochSec*1000 + t.UnixMilli()
}

// Name under which the VFS is registered. It panics after [VFS.Close], as [VFS.Set] does.
func (c *VFS) Name() string {
	c.mustBeOpen()
	return C.GoString(&c.v.name[0])
}

func (c *VFS) mustBeOpen() {
	if c.v == nil {
		panic("clockvfs: the VFS is closed")
	}
}

// Set the clock to t, which the next step of a statement that reads 'now' sees, to the millisecond.
// A step that is running keeps the time that it read.
func (c *VFS) Set(t time.Time) {
	c.mustBeOpen()
	C.s4ql_clock_set(c.v, C.sqlite3_int64(JulianMillis(t)))
}

// Close the VFS: unregister it and free it. Every connection that was opened through it must be
// closed first, and no connection may be opened through it while Close runs. Closing a closed VFS
// does nothing.
func (c *VFS) Close() error {
	if c.v == nil {
		return nil
	}
	if err := c.unregister(unsafe.Pointer(&c.v.base)); err != nil {
		return err
	}
	C.free(unsafe.Pointer(c.v))
	c.v = nil
	return nil
}
