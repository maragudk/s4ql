// The files of a connection. Every file records its failed reads, writes, and
// syncs for the connection, because SQLite does not report each of them: see
// s4ql_file_note. A disposable file also counts its bytes against a budget.
//
// Only disposable files have a budget. In the pinned SQLite,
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
	// failed is that of the VFS of the connection, and methods are those of a
	// file without a budget.
	int *failed;
	sqlite3_io_methods methods;
} s4ql_temp_file;

// Record the result rc of a read, a write, a truncate, a sync, a look at the
// size, or a map of the wal-index, if it is a failure of the disk: the first
// one that the binding has not yet looked at stays. A read past the end of a
// file is none, and neither is a lock that another connection holds.
static int s4ql_file_note(sqlite3_file *f, int rc) {
	if (rc != SQLITE_OK && rc != SQLITE_IOERR_SHORT_READ && ((rc & 0xff) == SQLITE_IOERR || (rc & 0xff) == SQLITE_FULL)) {
		int none = 0;
		__atomic_compare_exchange_n(((s4ql_temp_file *)f)->failed, &none, rc, 0, __ATOMIC_SEQ_CST, __ATOMIC_SEQ_CST);
	}
	return rc;
}

// A private extension of TOOBIG. FULL and IOERR can roll back the
// transaction even on a read. TOOBIG rolls it back only for a write without
// a statement journal, so a write that can sort must have one, as CREATE INDEX
// and an insert of several rows from a SELECT do.
// Check the VFS marker as well as the code.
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
	return s4ql_file_note(f, rc);
}

static int s4ql_file_write(sqlite3_file *f, const void *p, int n, sqlite3_int64 off) {
	sqlite3_int64 size = ((s4ql_temp_file *)f)->size;
	return s4ql_file_resize(f, MAX(size, off+n), p, n, off);
}

static int s4ql_file_truncate(sqlite3_file *f, sqlite3_int64 size) {
	return s4ql_file_resize(f, size, NULL, 0, 0);
}

#define S4QL_FORWARD(name, args, note, ...) \
	static int s4ql_file_##name args { \
		sqlite3_file *r = ((s4ql_temp_file *)f)->real; \
		return note(f, r->pMethods->name(r, __VA_ARGS__)); \
	}
#define S4QL_AS_IS(f, rc) (rc)
S4QL_FORWARD(xRead, (sqlite3_file *f, void *p, int n, sqlite3_int64 off), s4ql_file_note, p, n, off)
S4QL_FORWARD(xWrite, (sqlite3_file *f, const void *p, int n, sqlite3_int64 off), s4ql_file_note, p, n, off)
S4QL_FORWARD(xTruncate, (sqlite3_file *f, sqlite3_int64 size), s4ql_file_note, size)
S4QL_FORWARD(xSync, (sqlite3_file *f, int flags), s4ql_file_note, flags)
S4QL_FORWARD(xFileSize, (sqlite3_file *f, sqlite3_int64 *size), s4ql_file_note, size)
S4QL_FORWARD(xLock, (sqlite3_file *f, int level), S4QL_AS_IS, level)
S4QL_FORWARD(xUnlock, (sqlite3_file *f, int level), S4QL_AS_IS, level)
S4QL_FORWARD(xCheckReservedLock, (sqlite3_file *f, int *out), S4QL_AS_IS, out)
S4QL_FORWARD(xFileControl, (sqlite3_file *f, int op, void *arg), S4QL_AS_IS, op, arg)
S4QL_FORWARD(xShmMap, (sqlite3_file *f, int page, int size, int extend, void volatile **p), s4ql_file_note, page, size, extend, p)
S4QL_FORWARD(xShmLock, (sqlite3_file *f, int off, int n, int flags), S4QL_AS_IS, off, n, flags)
S4QL_FORWARD(xShmUnmap, (sqlite3_file *f, int del), S4QL_AS_IS, del)
S4QL_FORWARD(xFetch, (sqlite3_file *f, sqlite3_int64 off, int n, void **p), s4ql_file_note, off, n, p)
S4QL_FORWARD(xUnfetch, (sqlite3_file *f, sqlite3_int64 off, void *p), S4QL_AS_IS, off, p)
#undef S4QL_FORWARD
#undef S4QL_AS_IS

static void s4ql_file_xShmBarrier(sqlite3_file *f) {
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	r->pMethods->xShmBarrier(r);
}

static int s4ql_file_xClose(sqlite3_file *f) {
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	return r->pMethods->xClose(r);
}

static int s4ql_file_control(sqlite3_file *f, int op, void *arg) {
	// Never preallocate bytes outside xWrite and xTruncate.
	if (op == SQLITE_FCNTL_SIZE_HINT || op == SQLITE_FCNTL_CHUNK_SIZE) return SQLITE_NOTFOUND;
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	return r->pMethods->xFileControl(r, op, arg);
}

static int s4ql_file_sector(sqlite3_file *f) {
	sqlite3_file *r = ((s4ql_temp_file *)f)->real;
	return sqlite3OsSectorSize(r);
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

// Give a file without a budget the methods that the file of the lower VFS
// has, and no others: SQLite looks for shared memory by its version and by
// xShmMap.
static void s4ql_file_forward(s4ql_temp_file *t) {
	const sqlite3_io_methods *r = t->real->pMethods;
	sqlite3_io_methods *m = &t->methods;
	memset(m, 0, sizeof(*m));
	m->iVersion = MIN(r->iVersion, 3);
	m->xClose = s4ql_file_xClose;
	m->xRead = s4ql_file_xRead;
	m->xWrite = s4ql_file_xWrite;
	m->xTruncate = s4ql_file_xTruncate;
	m->xSync = s4ql_file_xSync;
	m->xFileSize = s4ql_file_xFileSize;
	m->xLock = s4ql_file_xLock;
	m->xUnlock = s4ql_file_xUnlock;
	m->xCheckReservedLock = s4ql_file_xCheckReservedLock;
	m->xFileControl = s4ql_file_xFileControl;
	m->xSectorSize = s4ql_file_sector;
	m->xDeviceCharacteristics = s4ql_file_device;
	if (r->iVersion >= 2 && r->xShmMap) {
		m->xShmMap = s4ql_file_xShmMap;
		m->xShmLock = s4ql_file_xShmLock;
		m->xShmBarrier = s4ql_file_xShmBarrier;
		m->xShmUnmap = s4ql_file_xShmUnmap;
	}
	if (r->iVersion >= 3 && r->xFetch) {
		m->xFetch = s4ql_file_xFetch;
		m->xUnfetch = s4ql_file_xUnfetch;
	}
	t->base.pMethods = m;
}
