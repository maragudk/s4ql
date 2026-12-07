// Package mattnrandom gives the copy of SQLite of github.com/mattn/go-sqlite3 the randomblob of
// [maragu.dev/s4ql/internal/sqlite/fixedrandom], whose bytes are a pure function of their number, in
// place of SQLite's own: after [Register], every connection that mattn opens has it, so that a test
// can compare the blobs of mattn's SQLite with those of an s4ql whose host gives the bytes of
// [maragu.dev/s4ql/internal/sqlite/fixedrandom.Fill].
//
// mattn gives a connection hook no handle of its connection, so the function comes through an
// automatic extension of SQLite, which SQLite calls for each connection that it opens. As in
// [maragu.dev/s4ql/internal/sqlite/crosscheck/mattnclock], the C code calls SQLite by name, so the
// program must link exactly one copy of SQLite whose symbols are global, mattn's, of the version of
// the sqlite3.h of [maragu.dev/s4ql/internal/sqlite]. The C of the function is the binding's
// fixedrandom.h, outside the directory of this package, so the go command does not rebuild this
// package when it changes, and a test of a stale build fails against the bytes of Go until the build
// cache is cleaned.
package mattnrandom

/*
#include "../../c/sqlite3.h"
#include "../../fixedrandom.h"

// s4ql_mattnrandom_init is the entry point of the automatic extension: it adds the fixed randomblob
// to the connection db.
static int s4ql_mattnrandom_init(sqlite3 *db, char **err, const sqlite3_api_routines *api) {
	(void)err;
	(void)api;
	return s4ql_add_fixed_randomblob(db);
}

static int s4ql_mattnrandom_register(void) {
	return sqlite3_auto_extension((void (*)(void))s4ql_mattnrandom_init);
}
*/
import "C"

import (
	"errors"
	"fmt"

	// The copy of SQLite whose functions the C code above calls.
	_ "github.com/mattn/go-sqlite3"
)

// Register the fixed randomblob with mattn's SQLite, for every connection that it opens from now on,
// in the whole program. Registering it again changes nothing.
func Register() error {
	if rc := C.s4ql_mattnrandom_register(); rc != C.SQLITE_OK {
		return fmt.Errorf("mattnrandom: register: %w", errors.New(C.GoString(C.sqlite3_errstr(rc))))
	}
	return nil
}
