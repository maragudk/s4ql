// Only disposable files come through here. In the pinned SQLite,
// vdbeSorterOpenTempFile asks for output flags. The TEMP rollback journal
// has the same open flags but sqlite3JournalOpen and memjrnlCreateFile
// both pass NULL for the output flags. Never refuse a recovery write.
#include <stdint.h>
#include <stdatomic.h>

extern uintptr_t s4qlTempOpen(uintptr_t);
extern int s4qlTempChange(uintptr_t, int64_t, int64_t);
extern void s4qlTempClose(uintptr_t, int64_t);

typedef struct {
	sqlite3_file base;
	sqlite3_file *real;
	uintptr_t budget;
	sqlite3_int64 size;
	atomic_bool *refused;
} s4ql_temp_file;

// A private extension of TOOBIG. FULL and IOERR can roll back the
// transaction even on a read. Check the VFS marker as well as the code.
#define S4QL_TEMP_LIMIT (SQLITE_TOOBIG | (0x534 << 8))

static int s4ql_file_close(sqlite3_file *f) {
	s4ql_temp_file *t = (s4ql_temp_file *)f;
	int rc = t->real->pMethods->xClose(t->real);
	s4qlTempClose(t->budget, t->size);
	return rc;
}

static int s4ql_file_resize(sqlite3_file *f, sqlite3_int64 size, const void *p, int n, sqlite3_int64 off) {
	s4ql_temp_file *t = (s4ql_temp_file *)f;
	sqlite3_int64 delta = size - t->size;
	if (delta > 0 && !s4qlTempChange(t->budget, delta, 0)) {
		atomic_store(t->refused, true);
		return S4QL_TEMP_LIMIT;
	}
	sqlite3_file *r = t->real;
	int rc = p ? r->pMethods->xWrite(r, p, n, off) : r->pMethods->xTruncate(r, size);
	if (rc == SQLITE_OK) {
		t->size = size;
		if (delta) s4qlTempChange(t->budget, MIN(delta, 0), delta);
	} else if (delta > 0) {
		s4qlTempChange(t->budget, -delta, 0);
	}
	return rc;
}

static int s4ql_file_write(sqlite3_file *f, const void *p, int n, sqlite3_int64 off) {
	sqlite3_int64 size = ((s4ql_temp_file *)f)->size;
	return s4ql_file_resize(f, MAX(size, off+n), p, n, off);
}

static int s4ql_file_truncate(sqlite3_file *f, sqlite3_int64 size) {
	return s4ql_file_resize(f, size, NULL, 0, 0);
}

#define S4QL_FORWARD(name, args, ...) \
	static int s4ql_file_##name args { \
		sqlite3_file *r = ((s4ql_temp_file *)f)->real; \
		return r->pMethods->name(r, __VA_ARGS__); \
	}
S4QL_FORWARD(xRead, (sqlite3_file *f, void *p, int n, sqlite3_int64 off), p, n, off)
S4QL_FORWARD(xSync, (sqlite3_file *f, int flags), flags)
S4QL_FORWARD(xFileSize, (sqlite3_file *f, sqlite3_int64 *size), size)
S4QL_FORWARD(xLock, (sqlite3_file *f, int level), level)
S4QL_FORWARD(xUnlock, (sqlite3_file *f, int level), level)
S4QL_FORWARD(xCheckReservedLock, (sqlite3_file *f, int *out), out)
#undef S4QL_FORWARD

static int s4ql_file_control(sqlite3_file *f, int op, void *arg) {
	// Never preallocate bytes outside xWrite and xTruncate.
	if (op == SQLITE_FCNTL_SIZE_HINT || op == SQLITE_FCNTL_CHUNK_SIZE) return SQLITE_NOTFOUND;
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	return r->pMethods->xFileControl(r, op, arg);
}

static int s4ql_file_sector(sqlite3_file *f) {
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	return r->pMethods->xSectorSize(r);
}

static int s4ql_file_device(sqlite3_file *f) {
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	return r->pMethods->xDeviceCharacteristics(r);
}

// No WAL or memory mapping on disposable files.
static const sqlite3_io_methods s4ql_file_methods = {
	1, s4ql_file_close, s4ql_file_xRead, s4ql_file_write, s4ql_file_truncate,
	s4ql_file_xSync, s4ql_file_xFileSize, s4ql_file_xLock, s4ql_file_xUnlock,
	s4ql_file_xCheckReservedLock, s4ql_file_control, s4ql_file_sector, s4ql_file_device
};
