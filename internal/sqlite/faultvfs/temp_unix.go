//go:build cgo && unix

package faultvfs

/*
#include <errno.h>
#include <stdbool.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
#include "../c/sqlite3.h"

static char *s4ql_path;
static bool s4ql_sweep;
static sqlite3_syscall_ptr s4ql_previous;

static int s4ql_unlink(const char *path) {
	if (s4ql_path) return unlink(path);
	if (s4ql_sweep) {
		// Another opener removes the file just before SQLite does.
		if (unlink(path) != 0) return -1;
		int rc = unlink(path);
		if (rc == -1 && errno == ENOENT) {
			s4ql_path = strdup(path);
			errno = ENOENT;
		}
		return rc;
	}
	s4ql_path = strdup(path);
	errno = EACCES;
	return -1;
}

static int s4ql_intercept(sqlite3_vfs *v, bool sweep) {
	s4ql_sweep = sweep;
	s4ql_previous = v->xGetSystemCall(v, "unlink");
	return v->xSetSystemCall(v, "unlink", (sqlite3_syscall_ptr)s4ql_unlink);
}

static char *s4ql_restore(sqlite3_vfs *v) {
	v->xSetSystemCall(v, "unlink", s4ql_previous);
	char *path = s4ql_path;
	s4ql_path = NULL;
	return path;
}
*/
import "C"

import (
	"errors"
	"unsafe"

	"maragu.dev/s4ql/internal/sqlite"
)

// Spill a temporary table. If sweep is true, remove the file just before
// SQLite unlinks it. Otherwise fail the unlink, leaving an empty file.
// The Unix VFS shares the override across all connections. No other SQLite
// operation may run during this call.
func Spill(c *sqlite.Conn, sweep bool) (path string, err error) {
	if err := c.Exec("pragma temp.cache_size = 1"); err != nil {
		return "", err
	}
	v := (*C.sqlite3_vfs)(sqlite.FindVFS(""))
	if v.iVersion < 3 || v.xGetSystemCall == nil || v.xSetSystemCall == nil || C.s4ql_intercept(v, C.bool(sweep)) != C.SQLITE_OK {
		return "", errors.New("faultvfs: cannot intercept unlink")
	}
	defer func() {
		p := C.s4ql_restore(v)
		path = C.GoString(p)
		C.free(unsafe.Pointer(p))
	}()
	return "", c.Exec("create temp table spill as select zeroblob(131072) as data")
}
