// Package mattnclock is a [clockvfs.VFS] in the copy of SQLite of github.com/mattn/go-sqlite3: a VFS
// whose clock a test sets, registered with mattn's SQLite, so that a connection of mattn that is
// opened through it, with the parameter vfs of its data source name, sees 'now' as the time that
// the test set.
//
// The C code calls sqlite3_vfs_find, sqlite3_vfs_register, and sqlite3_vfs_unregister by name, so
// the program must link exactly one copy of SQLite whose symbols are global, mattn's, and that copy
// must be of the version of the sqlite3.h of [maragu.dev/s4ql/internal/sqlite], whose declarations
// it uses. The names are resolved only when the program is linked, which cmd/go then does with the
// external linker.
package mattnclock

/*
#include "../../c/sqlite3.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	// The copy of SQLite whose functions the C code above calls.
	_ "github.com/mattn/go-sqlite3"

	"maragu.dev/s4ql/internal/sqlite/clockvfs"
)

// New VFS of mattn's SQLite, registered, whose clock is at now. [clockvfs.VFS.Close] frees it, after
// every connection that was opened through it is closed.
func New(now time.Time) (*clockvfs.VFS, error) {
	return clockvfs.NewIn(clockvfs.Library{
		Default: func() unsafe.Pointer {
			return unsafe.Pointer(C.sqlite3_vfs_find(nil))
		},
		Register: func(vfs unsafe.Pointer) error {
			return result("register", C.sqlite3_vfs_register((*C.sqlite3_vfs)(vfs), 0))
		},
		Unregister: func(vfs unsafe.Pointer) error {
			return result("unregister", C.sqlite3_vfs_unregister((*C.sqlite3_vfs)(vfs)))
		},
	}, now)
}

// result of the call of SQLite named what, which gave the code rc: nil for SQLITE_OK, and an error
// with SQLite's text of the code otherwise.
func result(what string, rc C.int) error {
	if rc == C.SQLITE_OK {
		return nil
	}
	return fmt.Errorf("mattnclock: %v the VFS: %w", what, errors.New(C.GoString(C.sqlite3_errstr(rc))))
}
