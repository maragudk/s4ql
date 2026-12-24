// A connection's VFS. It records the failures of the disk on every file of
// the connection. SQLite opens sorts, temporary databases, and statement
// journals with a NULL name. Give those opens a name beside the main database,
// leaving creation, permissions, and unlink-on-open to the Unix VFS.

#include <stdbool.h>
#include "tempfile.h"

typedef struct {
	sqlite3_vfs base;
	sqlite3_vfs *real;
	char name[64];
	char *prefix;
	uintptr_t handle;
	atomic_bool refused;
	// failed is the result code of the first failure of the disk on a file of
	// the connection since the binding last took it, or 0: see s4ql_file_note.
	// C and Go use it with atomic operations only.
	int failed;
} s4ql_temp_vfs;

static int s4ql_temp_refused(s4ql_temp_vfs *t) {
	return t && atomic_exchange(&t->refused, false);
}

static int s4ql_temp_open_real(sqlite3_vfs *v, sqlite3_filename name, sqlite3_file *f, int flags, int *out) {
	s4ql_temp_vfs *t = (s4ql_temp_vfs *)v;
	sqlite3_vfs *real = t->real;
	if (name) return real->xOpen(real, name, f, flags, out);

	f->pMethods = 0;
	if (!t->prefix || !(flags & SQLITE_OPEN_DELETEONCLOSE) || !(flags & SQLITE_OPEN_EXCLUSIVE)) {
		return SQLITE_IOERR_GETTEMPPATH;
	}
	// The lower VFS can keep the name until xClose. Put it after the file
	// in SQLite's allocation, with the extra NUL the Unix VFS expects.
	char *path = (char *)f + real->szOsFile + 4;
	memset(path-4, 0, 4);
	sqlite3_uint64 r[2];
	sqlite3_randomness(sizeof(r), r);
	sqlite3_snprintf(v->mxPathname+1, path, "%s%016llx%016llx", t->prefix, r[0], r[1]);
	path[strlen(path)+1] = 0;

#if SQLITE_OS_WIN
	// winOpen creates the file with FILE_FLAG_DELETE_ON_CLOSE.
	return real->xOpen(real, path, f, flags, out);
#else
	// Do not let a failed exclusive create retry as a read-only open
	// of a file that already exists.
	struct stat st;
	if (lstat(path, &st) == 0 || errno != ENOENT) return SQLITE_CANTOPEN;
	int rc = real->xOpen(real, path, f, flags, out);
	// unixOpen ignores the result of unlink. A sweep can safely remove
	// the empty file first: the open descriptor is still ours. Only
	// allow writes once we know the name is gone.
	if (rc == SQLITE_OK && (lstat(path, &st) == 0 || errno != ENOENT)) {
		f->pMethods->xClose(f);
		f->pMethods = 0;
		return SQLITE_IOERR_DELETE;
	}
	return rc;
#endif
}

static int s4ql_temp_open(sqlite3_vfs *v, sqlite3_filename name, sqlite3_file *f, int flags, int *out) {
	s4ql_temp_vfs *t = (s4ql_temp_vfs *)v;
	uintptr_t budget = 0;
	if (!name && t->handle && ((flags & SQLITE_OPEN_TRANSIENT_DB) ||
			((flags & SQLITE_OPEN_TEMP_JOURNAL) && out))) {
		budget = s4qlTempOpen(t->handle);
	}

	s4ql_temp_file *file = (s4ql_temp_file *)f;
	file->base.pMethods = NULL;
	file->real = (sqlite3_file *)((char *)f + ROUND8(sizeof(*file)));
	// A lower VFS that fails before it touches the file leaves it as it is.
	file->real->pMethods = NULL;
	int rc = s4ql_temp_open_real(v, name, file->real, flags, out);
	if (rc != SQLITE_OK) {
		// SQLite closes a file whose open failed if it has methods. This one
		// gets none, so close the lower file here.
		if (file->real->pMethods) file->real->pMethods->xClose(file->real);
		if (budget) s4qlTempClose(budget, 0);
		return rc;
	}
	file->size = 0;
	file->budget = budget;
	file->refused = &t->refused;
	file->failed = &t->failed;
	if (budget) file->base.pMethods = &s4ql_file_methods;
	else s4ql_file_forward(file);
	return SQLITE_OK;
}

// Forward the other VFS methods with the original receiver, also when the
// underlying VFS has state of its own.
#define S4QL_BASE(v) (((s4ql_temp_vfs *)(v))->real)

static int s4ql_temp_delete(sqlite3_vfs *v, const char *path, int syncDir) {
	return S4QL_BASE(v)->xDelete(S4QL_BASE(v), path, syncDir);
}

static int s4ql_temp_access(sqlite3_vfs *v, const char *path, int flags, int *out) {
	return S4QL_BASE(v)->xAccess(S4QL_BASE(v), path, flags, out);
}

static int s4ql_temp_full_path(sqlite3_vfs *v, const char *path, int n, char *out) {
	s4ql_temp_vfs *t = (s4ql_temp_vfs *)v;
	int rc = t->real->xFullPathname(t->real, path, n, out);
	// SQLite promises the lower VFS a buffer of at least mxPathname+1.
	// Keep that size and reserve the spill suffix on the resolved main
	// path. SQLite's own check only reserves eight bytes for "-journal".
	if (!t->prefix && (rc == SQLITE_OK || rc == SQLITE_OK_SYMLINK)
			&& strlen(out) + sizeof("-s4ql-temp-") - 1 + 32 > (size_t)v->mxPathname) {
		return SQLITE_CANTOPEN;
	}
	return rc;
}

static int s4ql_temp_randomness(sqlite3_vfs *v, int n, char *out) {
	return S4QL_BASE(v)->xRandomness(S4QL_BASE(v), n, out);
}

static int s4ql_temp_sleep(sqlite3_vfs *v, int us) {
	return S4QL_BASE(v)->xSleep(S4QL_BASE(v), us);
}

static int s4ql_temp_time(sqlite3_vfs *v, double *out) {
	return S4QL_BASE(v)->xCurrentTime(S4QL_BASE(v), out);
}

static int s4ql_temp_time64(sqlite3_vfs *v, sqlite3_int64 *out) {
	return S4QL_BASE(v)->xCurrentTimeInt64(S4QL_BASE(v), out);
}

static int s4ql_temp_error(sqlite3_vfs *v, int n, char *out) {
	return S4QL_BASE(v)->xGetLastError(S4QL_BASE(v), n, out);
}

// Keep the VFS registered until close. ATTACH, including that of VACUUM,
// looks it up by name again. Never change the default.
static int s4ql_open(const char *path, sqlite3 **db, int flags, const char *vfs, s4ql_temp_vfs **temp, bool temporary) {
	if (!*path || !strcmp(path, ":memory:")) return sqlite3_open_v2(path, db, flags, vfs);
	if (temporary) path = "";
	sqlite3_vfs *real = sqlite3_vfs_find(vfs);
	if (!real) return sqlite3_open_v2(path, db, flags, vfs);
	s4ql_temp_vfs *t = calloc(1, sizeof(*t));
	if (!t) return SQLITE_NOMEM;
	*temp = t;
	t->real = real;
	sqlite3_snprintf(sizeof(t->name), t->name, "s4ql-temp-%p", (void *)t);
	t->base.iVersion = 2;
	t->base.zName = t->name;
	t->base.mxPathname = real->mxPathname;
	// Four leading zeros for SQLite's URI helpers, two trailing zeros,
	// and padding for SQLite allocations of several consecutive files.
	t->base.szOsFile = ROUND8(sizeof(s4ql_temp_file)) + ROUND8(real->szOsFile + 4 + real->mxPathname + 2);
	t->base.xOpen = s4ql_temp_open;
	if (real->xDelete) t->base.xDelete = s4ql_temp_delete;
	t->base.xAccess = s4ql_temp_access;
	t->base.xFullPathname = s4ql_temp_full_path;
	t->base.xRandomness = s4ql_temp_randomness;
	t->base.xSleep = s4ql_temp_sleep;
	if (real->xCurrentTime) t->base.xCurrentTime = s4ql_temp_time;
	if (real->iVersion >= 2 && real->xCurrentTimeInt64) t->base.xCurrentTimeInt64 = s4ql_temp_time64;
	if (real->xGetLastError) t->base.xGetLastError = s4ql_temp_error;
	int rc = sqlite3_vfs_register(&t->base, 0);
	return rc == SQLITE_OK ? sqlite3_open_v2(path, db, flags, t->name) : rc;
}

static void s4ql_temp_free(s4ql_temp_vfs *t) {
	if (!t) return;
	sqlite3_vfs_unregister(&t->base);
	free(t->prefix);
	free(t);
}
