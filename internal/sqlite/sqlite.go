// Package sqlite is a small cgo binding to the official SQLite C code vendored in the c directory,
// built with the compile options in options.h.
//
// It is deliberately small: opening and closing a database, through a VFS by its name if need be,
// finding and registering a VFS, preparing one statement, binding and reading integers, reals, text,
// blobs, and NULL, stepping, also with a context that interrupts the step when it ends, resetting, and
// finalizing, and reading how much memory SQLite uses. Each statement runs in its own transaction, as
// SQLite does outside BEGIN and COMMIT.
//
// SQLite's C code is compiled into this package with file-local symbols, so this package can share a
// binary with another copy of SQLite without the two clashing at link time. Two copies of SQLite in
// one process must never open the same database file: POSIX advisory locks belong to the process,
// and each copy tracks its own, so one copy can release the other's locks.
//
// [Conn] and [Stmt] are not safe for concurrent use.
package sqlite

/*
// SQLite's public functions and variables are made static, so they are local to this translation
// unit and cannot clash with another copy of SQLite in the same binary. Because of this, all C calls
// in this package must be in this file, and this file must not use //export, which would copy this
// preamble into a second translation unit. The Go callbacks are exported in progress.go and
// tempbudget_native.go, whose preamble has declarations only.
#define SQLITE_API static

#include "options.h"
#include "source.h"
#include "c/sqlite3.c"
#include "fixedrandom.h"
#include "tempvfs.h"

#cgo !darwin LDFLAGS: -lm

// s4ql_prepare the first statement of the n bytes at sql, and set *tail to the offset of the first
// byte after it, or to -1 when SQLite did not say where it stopped, as when it refused the text
// before parsing it.
static int s4ql_prepare(sqlite3 *db, const char *sql, int n, sqlite3_stmt **stmt, int *tail) {
	const char *end = 0;
	if (sql == 0) {
		sql = "";
	}
	int rc = sqlite3_prepare_v3(db, sql, n, 0, stmt, &end);
	*tail = end == 0 ? -1 : (int)(end - sql);
	return rc;
}

// s4ql_deny_process_pragmas is an authorizer that denies the PRAGMAs that change settings for the
// whole process, and allows everything else.
static int s4ql_deny_process_pragmas(void *arg, int action, const char *a, const char *b, const char *c, const char *d) {
	(void)arg; (void)b; (void)c; (void)d;
	if (action != SQLITE_PRAGMA || a == 0) {
		return SQLITE_OK;
	}
	static const char *const denied[] = {"soft_heap_limit", "hard_heap_limit", "temp_store_directory", "data_store_directory"};
	for (int i = 0; i < (int)(sizeof(denied) / sizeof(denied[0])); i++) {
		if (sqlite3_stricmp(a, denied[i]) == 0) {
			return SQLITE_DENY;
		}
	}
	return SQLITE_OK;
}

static int s4ql_set_deny_process_pragmas(sqlite3 *db) {
	return sqlite3_set_authorizer(db, s4ql_deny_process_pragmas, 0);
}

// s4ql_no_checkpoint_on_close on the connection: SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE.
static int s4ql_no_checkpoint_on_close(sqlite3 *db) {
	return sqlite3_db_config(db, SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE, 1, (int *)0);
}

// s4ql_keep_plans on the connection: SQLITE_DBCONFIG_ENABLE_QPSG.
static int s4ql_keep_plans(sqlite3 *db) {
	return sqlite3_db_config(db, SQLITE_DBCONFIG_ENABLE_QPSG, 1, (int *)0);
}

// s4ql_checkpointed is what s4ql_checkpoint gives: the result code, and the two numbers of
// sqlite3_wal_checkpoint_v2.
typedef struct s4ql_checkpointed {
	int rc, log, copied;
} s4ql_checkpointed;

// s4ql_checkpoint the schema main in the mode.
static s4ql_checkpointed s4ql_checkpoint(sqlite3 *db, int mode) {
	s4ql_checkpointed c;
	c.rc = sqlite3_wal_checkpoint_v2(db, "main", mode, &c.log, &c.copied);
	return c;
}

// s4ql_order of the texts of two values, byte by byte with a prefix first: -1, 0, or 1. It sets
// *nomem if a text cannot be made.
static int s4ql_order(sqlite3_value *a, sqlite3_value *b, int *nomem) {
	const unsigned char *x = sqlite3_value_text(a);
	int nx = sqlite3_value_bytes(a);
	const unsigned char *y = sqlite3_value_text(b);
	int ny = sqlite3_value_bytes(b);
	if (x == 0 || y == 0) {
		*nomem = 1;
		return 0;
	}
	int n = nx < ny ? nx : ny;
	int c = n > 0 ? memcmp(x, y, (size_t)n) : 0;
	if (c == 0) {
		c = nx - ny;
	}
	return c < 0 ? -1 : c > 0;
}

// s4ql_test_order is the stub of regexp, match, and glob that s4ql_add_test_functions registers:
// NULL if an argument is NULL, else the order of the first argument to the second, and with a third
// argument 3 times that plus the order of the second to the third.
static void s4ql_test_order(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
	for (int i = 0; i < argc; i++) {
		if (sqlite3_value_type(argv[i]) == SQLITE_NULL) {
			sqlite3_result_null(ctx);
			return;
		}
	}
	int nomem = 0;
	int r = s4ql_order(argv[0], argv[1], &nomem);
	if (argc == 3) {
		r = 3 * r + s4ql_order(argv[1], argv[2], &nomem);
	}
	if (nomem) {
		sqlite3_result_error_nomem(ctx);
		return;
	}
	sqlite3_result_int(ctx, r);
}

static int s4ql_add_test_functions(sqlite3 *db) {
	static const struct {
		const char *name;
		int args;
	} fs[] = {{"regexp", 2}, {"regexp", 3}, {"match", 2}, {"match", 3}, {"glob", 3}};
	for (int i = 0; i < (int)(sizeof(fs) / sizeof(fs[0])); i++) {
		int rc = sqlite3_create_function_v2(db, fs[i].name, fs[i].args, SQLITE_UTF8 | SQLITE_DETERMINISTIC | SQLITE_INNOCUOUS, 0, s4ql_test_order, 0, 0, 0);
		if (rc != SQLITE_OK) {
			return rc;
		}
	}
	return SQLITE_OK;
}

// s4ql_bind_text binds the n bytes at text to parameter i as text. SQLite copies the bytes before it
// returns. A NULL pointer with n of zero binds the empty text, where sqlite3_bind_text64 would bind
// NULL.
static int s4ql_bind_text(sqlite3_stmt *stmt, int i, const char *text, sqlite3_uint64 n) {
	if (text == 0) {
		text = "";
	}
	return sqlite3_bind_text64(stmt, i, text, n, SQLITE_TRANSIENT, SQLITE_UTF8);
}

// s4ql_bind_blob binds the n bytes at blob to parameter i as a blob. SQLite copies the bytes before it
// returns. A NULL pointer with n of zero binds the empty blob, where sqlite3_bind_blob64 would bind
// NULL.
static int s4ql_bind_blob(sqlite3_stmt *stmt, int i, const void *blob, sqlite3_uint64 n) {
	if (blob == 0) {
		blob = "";
	}
	return sqlite3_bind_blob64(stmt, i, blob, n, SQLITE_TRANSIENT);
}

// s4ql_cell is a value of a row, as s4ql_row reads it. The address of the bytes of a text or a blob is an
// integer, so that Go does not look for pointers in the cells of each call.
typedef struct s4ql_cell {
	sqlite3_int64 integer;
	double real;
	uintptr_t bytes;
	int size;
	int type;
} s4ql_cell;

// s4ql_row reads n values of the current row, from the column first on, into cells, in one call from Go
// where each value would take two or three. It returns the number of columns of the row, and reads
// nothing if the values are not all in it. The mutex of the connection is held, so that the values are
// protected ones, which sqlite3_value_* may read.
static int s4ql_row(sqlite3_stmt *stmt, int first, int n, s4ql_cell *cells) {
	int have = sqlite3_data_count(stmt);
	if (first < 0 || n > have || first > have - n) {
		return have;
	}
	sqlite3_mutex *mutex = sqlite3_db_mutex(sqlite3_db_handle(stmt));
	sqlite3_mutex_enter(mutex);
	for (int i = 0; i < n; i++) {
		sqlite3_value *v = sqlite3_column_value(stmt, first + i);
		s4ql_cell *c = &cells[i];
		c->type = sqlite3_value_type(v);
		switch (c->type) {
		case SQLITE_INTEGER:
			c->integer = sqlite3_value_int64(v);
			break;
		case SQLITE_FLOAT:
			c->real = sqlite3_value_double(v);
			break;
		case SQLITE_TEXT:
			c->bytes = (uintptr_t)sqlite3_value_text(v);
			c->size = sqlite3_value_bytes(v);
			break;
		case SQLITE_BLOB:
			c->bytes = (uintptr_t)sqlite3_value_blob(v);
			c->size = sqlite3_value_bytes(v);
			break;
		}
	}
	sqlite3_mutex_leave(mutex);
	return have;
}

// s4ql_rest puts the statement at rest: reset, and without the values of its parameters.
static int s4ql_rest(sqlite3_stmt *stmt) {
	int rc = sqlite3_reset(stmt);
	sqlite3_clear_bindings(stmt);
	return rc;
}

// s4ql_failed reports whether a failure of the disk is recorded for the connection, which SQLite may not have reported:
// see s4ql_file_note.
static int s4ql_failed(s4ql_temp_vfs *temp) {
	return temp && __atomic_load_n(&temp->failed, __ATOMIC_RELAXED) != 0;
}

// s4ql_bind binds the n values of cells to the parameters from the first on. The bytes of a text or a blob are at the
// offset that its cell gives in bytes, which SQLite copies.
static int s4ql_bind(sqlite3_stmt *stmt, int n, const s4ql_cell *cells, const char *bytes) {
	for (int i = 0; i < n; i++) {
		const s4ql_cell *c = &cells[i];
		int rc;
		switch (c->type) {
		case SQLITE_INTEGER:
			rc = sqlite3_bind_int64(stmt, i + 1, c->integer);
			break;
		case SQLITE_FLOAT:
			rc = sqlite3_bind_double(stmt, i + 1, c->real);
			break;
		case SQLITE_TEXT:
			rc = s4ql_bind_text(stmt, i + 1, bytes + c->bytes, (sqlite3_uint64)c->size);
			break;
		case SQLITE_BLOB:
			rc = s4ql_bind_blob(stmt, i + 1, bytes + c->bytes, (sqlite3_uint64)c->size);
			break;
		default:
			rc = sqlite3_bind_null(stmt, i + 1);
			break;
		}
		if (rc != SQLITE_OK) {
			return rc;
		}
	}
	return SQLITE_OK;
}

// s4ql_copy_bytes of the texts and the blobs of the n values of cells, one after another, to out from the offset *at on,
// which has room bytes, puts the offset there into each cell, and moves *at behind them. It reports 0, and changes nothing,
// if they do not fit, or if a value has no address, as when memory ran out.
static int s4ql_copy_bytes(int n, s4ql_cell *cells, char *out, int *at, int room) {
	sqlite3_int64 size = 0;
	for (int i = 0; i < n; i++) {
		if (cells[i].type == SQLITE_TEXT || cells[i].type == SQLITE_BLOB) {
			if (cells[i].bytes == 0 && (cells[i].size > 0 || cells[i].type == SQLITE_TEXT)) {
				return 0;
			}
			size += cells[i].size;
		}
	}
	if (size > room - *at) {
		return 0;
	}
	for (int i = 0; i < n; i++) {
		s4ql_cell *c = &cells[i];
		if (c->type != SQLITE_TEXT && c->type != SQLITE_BLOB) {
			continue;
		}
		if (c->size > 0) {
			memcpy(out + *at, (const char *)c->bytes, (size_t)c->size);
		}
		c->bytes = (uintptr_t)*at;
		*at += c->size;
	}
	return 1;
}

// The stages at which the calls below end, for the binding to go on from: the statement is at rest; a bind failed with
// the result; the last step gave the result, which the binding judges; or the statement stands at its first row, whose
// values are in the cells where it has enough columns; or the statement has given as many rows as were asked for.
enum { S4QL_RESTS, S4QL_BIND, S4QL_STEP, S4QL_ROW, S4QL_MORE };

typedef struct s4ql_ran {
	int stage;
	int result;
	// columns of the row, and rows that the statement has given.
	int columns;
	sqlite3_int64 rows;
	// left is whether the step ended the transaction, as s4ql_step_interruptible says.
	int left;
} s4ql_ran;

// s4ql_run a statement at rest from its start to its end, in one crossing: bind the values of args, whose bytes are at
// in, step it until it has no more rows, read the first n values of its first row into cells, with their bytes
// at out from *at on, and put it at rest. It stands at the first row if the bytes of that do not fit in room.
static s4ql_ran s4ql_run(sqlite3_stmt *stmt, s4ql_temp_vfs *temp, int nargs, const s4ql_cell *args, const char *in, int n, s4ql_cell *cells, char *out, int *at, int room) {
	s4ql_ran r = {S4QL_BIND, 0, 0, 0, 0};
	if ((r.result = s4ql_bind(stmt, nargs, args, in)) != SQLITE_OK) {
		return r;
	}
	for (;;) {
		r.result = sqlite3_step(stmt);
		if ((r.result != SQLITE_ROW && r.result != SQLITE_DONE) || s4ql_failed(temp)) {
			r.stage = S4QL_STEP;
			return r;
		}
		if (r.result == SQLITE_DONE) {
			r.stage = S4QL_RESTS;
			r.result = s4ql_rest(stmt);
			return r;
		}
		if (r.rows++ == 0 && n > 0) {
			r.columns = s4ql_row(stmt, 0, n, cells);
			if (r.columns < n || !s4ql_copy_bytes(n, cells, out, at, room)) {
				r.stage = S4QL_ROW;
				return r;
			}
		}
	}
}

// s4ql_run_first is s4ql_run into the start of the room.
static s4ql_ran s4ql_run_first(sqlite3_stmt *stmt, s4ql_temp_vfs *temp, int nargs, const s4ql_cell *args, const char *in, int n, s4ql_cell *cells, char *out, int room) {
	int at = 0;
	return s4ql_run(stmt, temp, nargs, args, in, n, cells, out, &at, room);
}

// s4ql_running is a statement of s4ql_run_all, which reads n values of its first row, and how its run ended. With ends
// set, it is the last that runs where the first of the values is the integer until.
typedef struct s4ql_running {
	sqlite3_stmt *stmt;
	int n;
	int ends;
	sqlite3_int64 until;
	s4ql_ran ran;
} s4ql_running;

// s4ql_run_all the statements, without arguments, one after another, each as s4ql_run does and with its cells and its bytes
// behind those of the one before it. It gives how many it ran: all of them, up to the first that did not end at rest
// without an error, or up to the last by its until.
static int s4ql_run_all(s4ql_temp_vfs *temp, int count, s4ql_running *all, s4ql_cell *cells, char *out, int room) {
	int at = 0;
	for (int i = 0; i < count; i++) {
		all[i].ran = s4ql_run(all[i].stmt, temp, 0, 0, 0, all[i].n, cells, out, &at, room);
		if (all[i].ran.stage != S4QL_RESTS || all[i].ran.result != SQLITE_OK) {
			return i + 1;
		}
		if (all[i].ends && all[i].n > 0 && all[i].ran.rows > 0 && cells->type == SQLITE_INTEGER && cells->integer == all[i].until) {
			return i + 1;
		}
		cells += all[i].n;
	}
	return count;
}

// s4ql_step_row steps, and reads the first n values of the row, or puts the statement at rest after its last row.
static s4ql_ran s4ql_step_row(sqlite3_stmt *stmt, s4ql_temp_vfs *temp, int n, s4ql_cell *cells) {
	s4ql_ran r = {S4QL_STEP, sqlite3_step(stmt), 0, 0, 0};
	if (s4ql_failed(temp)) {
		return r;
	}
	if (r.result == SQLITE_ROW) {
		r.stage = S4QL_ROW;
		r.columns = s4ql_row(stmt, 0, n, cells);
	} else if (r.result == SQLITE_DONE) {
		r.stage = S4QL_RESTS;
		r.result = s4ql_rest(stmt);
	}
	return r;
}

// s4ql_disable_lookaside on the connection, so that every allocation goes through malloc and free.
static int s4ql_disable_lookaside(sqlite3 *db) {
	return sqlite3_db_config(db, SQLITE_DBCONFIG_LOOKASIDE, (void *)0, 0, 0);
}

// s4qlInterrupted is in progress.go: nonzero once the context of the step that the handle h is for
// has ended.
extern int s4qlInterrupted(uintptr_t h);

// s4ql_progress_arg is what s4ql_progress reads: the statement of the step and the handle of what
// Go reads.
typedef struct s4ql_progress_arg {
	sqlite3_stmt *stmt;
	uintptr_t h;
} s4ql_progress_arg;

// s4ql_progress is the progress handler of a step of s4ql_step_interruptible. It stops the step
// only while the statement runs. SQLite calls the handler once more on its way out of a step, if it
// is due then, also of a step that has ended the statement or failed, and a handler that returns
// nonzero there turns the step's result into SQLITE_INTERRUPT: an I/O error, which has rolled back
// the whole transaction of the connection, would then look like a harmless stop. A statement that
// has ended, by its end or by an error, is no longer busy (https://sqlite.org/c3ref/stmt_busy.html),
// and the handler leaves its result as it is.
static int s4ql_progress(void *arg) {
	s4ql_progress_arg *a = arg;
	if (!sqlite3_stmt_busy(a->stmt)) {
		return 0;
	}
	return s4qlInterrupted(a->h);
}

// s4ql_step_interruptible steps stmt with s4ql_progress as the progress handler of its connection,
// with the handle h, which SQLite calls every period instructions of its virtual machine and which
// ends the step with SQLITE_INTERRUPT when it returns nonzero. The handler is removed before the
// function returns, so it runs in this step and in no other. It sets *left to 1 if the connection
// was in a transaction before the step and is not after it, and to 0 otherwise.
static int s4ql_step_interruptible(sqlite3_stmt *stmt, uintptr_t h, int period, int *left) {
	sqlite3 *db = sqlite3_db_handle(stmt);
	int inTx = !sqlite3_get_autocommit(db);
	s4ql_progress_arg arg = {stmt, h};
	sqlite3_progress_handler(db, period, s4ql_progress, &arg);
	int rc = sqlite3_step(stmt);
	sqlite3_progress_handler(db, 0, 0, 0);
	*left = inTx && sqlite3_get_autocommit(db);
	return rc;
}

// s4ql_start binds the values of args to a statement at rest, whose bytes are at in, steps it to its first row, as
// s4ql_step_interruptible does for a handle that is not 0, and reads the first n values of the row, or puts the statement
// at rest if it has none.
static s4ql_ran s4ql_start(sqlite3_stmt *stmt, s4ql_temp_vfs *temp, uintptr_t h, int period, int nargs, const s4ql_cell *args, const char *in, int n, s4ql_cell *cells) {
	s4ql_ran r = {S4QL_BIND, 0, 0, 0, 0};
	if ((r.result = s4ql_bind(stmt, nargs, args, in)) != SQLITE_OK) {
		return r;
	}
	r.stage = S4QL_STEP;
	r.result = h ? s4ql_step_interruptible(stmt, h, period, &r.left) : sqlite3_step(stmt);
	if (s4ql_failed(temp)) {
		return r;
	}
	if (r.result == SQLITE_ROW) {
		r.stage = S4QL_ROW;
		r.columns = s4ql_row(stmt, 0, n, cells);
	} else if (r.result == SQLITE_DONE) {
		r.stage = S4QL_RESTS;
		r.result = s4ql_rest(stmt);
	}
	return r;
}

// s4ql_step_rows steps the statement up to most times, and reads the first n values of each row into the cells behind
// those of the row before it, with their bytes at out, which has room bytes. If stands is set, the statement stands at a row
// that the last call did not read, which is then the first. A handle that is not 0 stops the first step, as
// s4ql_step_interruptible says. It puts the statement at rest after its last row, and stands at a row, whose
// values are in the cells behind those of the rows, if the bytes of that do not fit in what is left of the room.
static s4ql_ran s4ql_step_rows(sqlite3_stmt *stmt, s4ql_temp_vfs *temp, uintptr_t h, int period, int stands, int n, int most, s4ql_cell *cells, char *out, int room) {
	s4ql_ran r = {S4QL_STEP, 0, 0, 0, 0};
	int at = 0;
	for (;; stands = 0, h = 0) {
		if (!stands) {
			r.result = h ? s4ql_step_interruptible(stmt, h, period, &r.left) : sqlite3_step(stmt);
			if ((r.result != SQLITE_ROW && r.result != SQLITE_DONE) || s4ql_failed(temp)) {
				return r;
			}
			if (r.result == SQLITE_DONE) {
				r.stage = S4QL_RESTS;
				r.result = s4ql_rest(stmt);
				return r;
			}
		}
		r.columns = s4ql_row(stmt, 0, n, cells);
		if (r.columns < n || !s4ql_copy_bytes(n, cells, out, &at, room)) {
			r.stage = S4QL_ROW;
			return r;
		}
		cells += n;
		if (++r.rows == most) {
			r.stage = S4QL_MORE;
			return r;
		}
	}
}

// s4ql_start_rows binds the values of args to a statement at rest, whose bytes are at in, and goes on as s4ql_step_rows.
static s4ql_ran s4ql_start_rows(sqlite3_stmt *stmt, s4ql_temp_vfs *temp, uintptr_t h, int period, int nargs, const s4ql_cell *args, const char *in, int n, int most, s4ql_cell *cells, char *out, int room) {
	int rc = s4ql_bind(stmt, nargs, args, in);
	if (rc != SQLITE_OK) {
		s4ql_ran r = {S4QL_BIND, rc, 0, 0, 0};
		return r;
	}
	return s4ql_step_rows(stmt, temp, h, period, 0, n, most, cells, out, room);
}

// s4ql_random_counter counts draws and total bytes produced by s4ql_counting_randomblob.
typedef struct s4ql_random_counter {
	sqlite3_uint64 draws;
	sqlite3_uint64 bytes;
} s4ql_random_counter;

// s4ql_counting_randomblob is SQLite's randomblob with each draw filled by its 1-based draw number,
// little-endian, repeated across the blob.
static void s4ql_counting_randomblob(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
	(void)argc;
	sqlite3_int64 n = sqlite3_value_int64(argv[0]);
	if (n < 1) {
		n = 1;
	}
	if (n > sqlite3_limit(sqlite3_context_db_handle(ctx), SQLITE_LIMIT_LENGTH, -1)) {
		sqlite3_result_error_toobig(ctx);
		return;
	}
	unsigned char *p = sqlite3_malloc64((sqlite3_uint64)n);
	if (p == 0) {
		sqlite3_result_error_nomem(ctx);
		return;
	}
	s4ql_random_counter *c = (s4ql_random_counter *)sqlite3_user_data(ctx);
	c->draws++;
	c->bytes += (sqlite3_uint64)n;
	sqlite3_uint64 d = c->draws;
	for (sqlite3_int64 i = 0; i < n; i++) {
		p[i] = (unsigned char)(d >> (8 * (i % 8)));
	}
	sqlite3_result_blob(ctx, p, (int)n, sqlite3_free);
}

// s4ql_add_counting_randomblob registers s4ql_counting_randomblob on db and stores its counter in
// *out on success. SQLite owns the counter and frees it when the function is replaced or db closes.
static int s4ql_add_counting_randomblob(sqlite3 *db, s4ql_random_counter **out) {
	s4ql_random_counter *c = sqlite3_malloc64(sizeof(s4ql_random_counter));
	if (c == 0) {
		return SQLITE_NOMEM;
	}
	c->draws = 0;
	c->bytes = 0;
	int rc = sqlite3_create_function_v2(db, "randomblob", 1, SQLITE_UTF8 | SQLITE_INNOCUOUS, c, s4ql_counting_randomblob, 0, 0, sqlite3_free);
	if (rc == SQLITE_OK) {
		*out = c;
	}
	return rc;
}

// s4ql_tokenize the NUL-terminated SQL text at z with sqlite3GetToken, and write the type and the
// length of each token into types and lens, which have room for max tokens. It stops after the token
// at the NUL, which has length 0, and returns the number of tokens, or -1 if they do not fit.
static int s4ql_tokenize(const unsigned char *z, int *types, sqlite3_int64 *lens, int max) {
	for (int k = 0; k < max; k++) {
		i64 n = sqlite3GetToken(z, &types[k]);
		lens[k] = n;
		if (n == 0) {
			return k + 1;
		}
		z += n;
	}
	return -1;
}
*/
import "C"

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"path/filepath"
	"runtime/cgo"
	"strings"
	"sync/atomic"
	"unsafe"
)

// Compile-time checks that the shared ABI constants match sqlite3.h.
const (
	_ = uint(openReadWrite-C.SQLITE_OPEN_READWRITE) + uint(C.SQLITE_OPEN_READWRITE-openReadWrite)
	_ = uint(openCreate-C.SQLITE_OPEN_CREATE) + uint(C.SQLITE_OPEN_CREATE-openCreate)
	_ = uint(openExtendedResultCode-C.SQLITE_OPEN_EXRESCODE) + uint(C.SQLITE_OPEN_EXRESCODE-openExtendedResultCode)
	_ = uint(TypeInteger-C.SQLITE_INTEGER) + uint(C.SQLITE_INTEGER-TypeInteger)
	_ = uint(TypeFloat-C.SQLITE_FLOAT) + uint(C.SQLITE_FLOAT-TypeFloat)
	_ = uint(TypeText-C.SQLITE_TEXT) + uint(C.SQLITE_TEXT-TypeText)
	_ = uint(TypeBlob-C.SQLITE_BLOB) + uint(C.SQLITE_BLOB-TypeBlob)
	_ = uint(TypeNull-C.SQLITE_NULL) + uint(C.SQLITE_NULL-TypeNull)
	_ = uint(CheckpointNoop-C.SQLITE_CHECKPOINT_NOOP) + uint(C.SQLITE_CHECKPOINT_NOOP-CheckpointNoop)
	_ = uint(CheckpointPassive-C.SQLITE_CHECKPOINT_PASSIVE) + uint(C.SQLITE_CHECKPOINT_PASSIVE-CheckpointPassive)
	_ = uint(codeMisuse-C.SQLITE_MISUSE) + uint(C.SQLITE_MISUSE-codeMisuse)
	_ = uint(codeRange-C.SQLITE_RANGE) + uint(C.SQLITE_RANGE-codeRange)
)

// errorFromConn for the result code rc of a call on db. The message is SQLite's message for the most
// recent failed call on db if that call failed with rc, and SQLite's description of rc otherwise,
// because not every failure sets the message.
func errorFromConn(db *C.sqlite3, rc C.int) error {
	if db == nil || C.sqlite3_extended_errcode(db) != rc {
		return &Error{Code: ResultCode(rc), Message: C.GoString(C.sqlite3_errstr(rc)), Offset: -1}
	}
	return &Error{Code: ResultCode(rc), Message: C.GoString(C.sqlite3_errmsg(db)), Offset: int(C.sqlite3_error_offset(db))}
}

// errorFromCode for the result code rc of a call on no connection, with SQLite's description of rc
// as its message and no offset.
func errorFromCode(rc int) error {
	return errorFromConn(nil, C.int(rc))
}

// Conn is a connection to a database.
type Conn struct {
	db     *C.sqlite3
	temp   *C.s4ql_temp_vfs
	budget *TempBudget
	// progress is what the progress handler of a step that [Stmt.StepContext] runs reads, through
	// its handle. Every statement of the connection shares it, which is one reason why a Conn and
	// its statements are not safe for concurrent use.
	progress *progress
	// scratch is shared by the statements of the connection too.
	scratch *scratch
	// randomCounter is the C-allocated draw counter owned by db when [Conn.AddCountingRandomblob]
	// is active, or nil otherwise.
	randomCounter *C.s4ql_random_counter
}

// openDatabase opens the database file at path through the VFS vfs with the flags of sqlite3_open_v2.
func openDatabase(path, vfs string, flags int, temporary bool) (*Conn, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var cvfs *C.char
	if vfs != "" {
		cvfs = C.CString(vfs)
		defer C.free(unsafe.Pointer(cvfs))
	}

	var db *C.sqlite3
	var temp *C.s4ql_temp_vfs
	rc := C.s4ql_open(cpath, &db, C.int(flags), cvfs, &temp, C.bool(temporary))
	if rc == C.SQLITE_OK && temporary {
		// A temporary database has no filename. Resolve the anchor through
		// the same VFS and with the same pathname limit as a named database.
		buf := make([]C.char, int(temp.base.mxPathname)+1)
		rc = C.s4ql_temp_full_path(&temp.base, cpath, C.int(len(buf)), &buf[0])
		if rc == C.SQLITE_OK_SYMLINK {
			rc = C.SQLITE_OK
		}
		if rc == C.SQLITE_OK {
			path = C.GoString(&buf[0])
		}
	}
	if rc == C.SQLITE_OK && asan {
		// The lookaside allocator reuses memory that the address sanitizer cannot see, so it would
		// hide a statement used after it is finalized.
		rc = C.s4ql_disable_lookaside(db)
	}
	if rc != C.SQLITE_OK {
		err := errorFromConn(db, rc)
		// The handle is allocated even when opening fails, unless memory ran out.
		C.sqlite3_close(db)
		C.s4ql_temp_free(temp)
		return nil, err
	}
	if temp != nil {
		// SQLite resolves symlinks and relative paths when it opens the main
		// database. Use the same path even after a change of working directory.
		if !temporary {
			path = C.GoString(C.sqlite3_db_filename(db, nil))
		}
		dir, base := filepath.Split(path)
		// Leave room for the suffix on a file system with 255-byte names.
		if len(base) > 255-len("-s4ql-temp-")-32 {
			base = fmt.Sprintf("%x", sha256.Sum256([]byte(base)))
		}
		temp.prefix = C.CString(dir + base + "-s4ql-temp-")
	}
	p := &progress{period: progressPeriod}
	p.handle = cgo.NewHandle(p)
	c := &Conn{db: db, temp: temp, progress: p, scratch: newScratch()}
	if temp != nil {
		temp.handle = C.uintptr_t(p.handle)
		p.conn = c
	}
	return c, nil
}

// Filename of the main database as resolved by the VFS.
func (c *Conn) Filename() string { return C.GoString(C.sqlite3_db_filename(c.db, nil)) }

func (c *Conn) tempPrefix() string {
	return C.GoString(c.temp.prefix)
}

// FindVFS registered under the given name, or SQLite's default VFS for the empty name. The result
// points to an sqlite3_vfs, and is nil if there is no such VFS, as for a name with a NUL byte.
func FindVFS(name string) unsafe.Pointer {
	if strings.IndexByte(name, 0) >= 0 {
		return nil
	}
	var cname *C.char
	if name != "" {
		cname = C.CString(name)
		defer C.free(unsafe.Pointer(cname))
	}
	return unsafe.Pointer(C.sqlite3_vfs_find(cname))
}

// RegisterVFS that vfs points to, an sqlite3_vfs, under its name, and not as the default VFS. The
// memory at vfs must stay valid, and in C memory, until [UnregisterVFS] has unregistered it and the
// last connection that was opened through it is closed.
func RegisterVFS(vfs unsafe.Pointer) error {
	if rc := C.sqlite3_vfs_register((*C.sqlite3_vfs)(vfs), 0); rc != C.SQLITE_OK {
		return errorFromConn(nil, rc)
	}
	return nil
}

// UnregisterVFS that [RegisterVFS] registered. Unregistering a VFS that is not registered does
// nothing.
func UnregisterVFS(vfs unsafe.Pointer) error {
	if rc := C.sqlite3_vfs_unregister((*C.sqlite3_vfs)(vfs)); rc != C.SQLITE_OK {
		return errorFromConn(nil, rc)
	}
	return nil
}

// Close the connection. It fails with SQLITE_BUSY, and leaves the connection open, if any statement
// prepared on it is not finalized. Closing a closed connection does nothing.
func (c *Conn) Close() error {
	if c.db == nil {
		return nil
	}
	if rc := C.sqlite3_close(c.db); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	c.db = nil
	C.s4ql_temp_free(c.temp)
	c.temp = nil
	c.randomCounter = nil
	c.progress.handle.Delete()
	return nil
}

// PrepareFirst prepares the first SQL statement of sql, and gives it with its tail: the offset of the
// first byte after it, which is after its semicolon, or at the end of the text if it has none. Unlike
// [Conn.Prepare], it accepts anything after the first statement, and leaves it unread. SQLite reads
// sql up to its first NUL byte, as it would read a C string, so a NUL byte ends the text. Empty
// statements, which are semicolons with nothing between them, are skipped. If the text has no
// statement, as for an empty text or one with only comments, the statement is nil and there is no
// error.
//
// On an error the tail is where SQLite's parser stopped reading: after the token it was reading when
// the error was raised, or at an unrecognized token. It is -1 when SQLite did not parse the text at
// all, as on a closed connection.
func (c *Conn) PrepareFirst(sql string) (*Stmt, int, error) {
	if c.db == nil {
		return nil, -1, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if len(sql) > math.MaxInt32 {
		return nil, -1, &Error{Code: C.SQLITE_TOOBIG, Message: "statement too long", Offset: -1}
	}

	var stmt *C.sqlite3_stmt
	var tail C.int
	rc := C.s4ql_prepare(c.db, (*C.char)(unsafe.Pointer(unsafe.StringData(sql))), C.int(len(sql)), &stmt, &tail)
	if rc != C.SQLITE_OK {
		if err := unreported(c.temp, rc); err != nil {
			return nil, int(tail), err
		}
		return nil, int(tail), errorFromConn(c.db, rc)
	}
	if stmt == nil {
		return nil, int(tail), nil
	}
	prepared.Add(1)
	return &Stmt{stmt: stmt, progress: c.progress, temp: c.temp, scratch: c.scratch}, int(tail), nil
}

// DenyProcessPragmas on the connection from now on: the PRAGMAs soft_heap_limit, hard_heap_limit,
// temp_store_directory, and data_store_directory, which change settings for the whole process when
// they are prepared, fail with SQLITE_AUTH and the message "not authorized". SQLite checks this after
// it has parsed the whole statement, so the statement's syntax is still checked.
func (c *Conn) DenyProcessPragmas() error {
	if c.db == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if rc := C.s4ql_set_deny_process_pragmas(c.db); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	return nil
}

// NoCheckpointOnClose for the connection from now on, SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE. Without
// it, the close of the last connection to a database in WAL mode checkpoints the write-ahead log
// into the database file and, if that succeeds, deletes the log. With it on the connection that
// closes last, the close copies nothing and the log stays, so that the next open recovers from it.
// It fails with SQLITE_MISUSE on a closed connection.
func (c *Conn) NoCheckpointOnClose() error {
	if c.db == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if rc := C.s4ql_no_checkpoint_on_close(c.db); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	return nil
}

// KeepPlans of the statements of the connection from now on, SQLITE_DBCONFIG_ENABLE_QPSG, SQLite's query
// planner stability guarantee: SQLite plans a statement by its text alone, and not by the values of its
// parameters too. Without it, SQLite prepares a statement again inside [Stmt.Step] when a parameter whose value
// it looked at has changed, such as one that `=` compares with a column, where the value was or is 0 or 1, the
// pattern of a LIKE, or a LIMIT. It fails with SQLITE_MISUSE on a closed connection.
func (c *Conn) KeepPlans() error {
	if c.db == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if rc := C.s4ql_keep_plans(c.db); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	return nil
}

// Checkpoint the write-ahead log of the database main in the mode, by sqlite3_wal_checkpoint_v2: what
// `pragma main.wal_checkpoint` does and gives, without a statement, which SQLite would prepare again for each
// run. The connection must have read the database before: until then, SQLite does not know that it has a
// write-ahead log, and gives -1 for both numbers. It fails with SQLITE_LOCKED while the connection reads or writes
// the database, in a transaction or in a statement that has not ended, as [Stmt.Step] does for a failure of the
// disk that SQLite did not report, and with SQLITE_MISUSE on a closed connection.
func (c *Conn) Checkpoint(mode CheckpointMode) (Checkpoint, error) {
	if c.db == nil {
		return Checkpoint{}, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	r := C.s4ql_checkpoint(c.db, C.int(mode))
	if err := unreported(c.temp, r.rc); err != nil {
		return Checkpoint{}, err
	}
	// The pragma makes its row of these too: SQLITE_BUSY alone is an answer, and any other failure, such as
	// the extended code SQLITE_BUSY_RECOVERY, an error.
	if r.rc != C.SQLITE_OK && r.rc != C.SQLITE_BUSY {
		return Checkpoint{}, errorFromConn(c.db, r.rc)
	}
	return Checkpoint{Busy: r.rc == C.SQLITE_BUSY, Log: int(r.log), Copied: int(r.copied)}, nil
}

// AddTestFunctions to the connection: stubs of the functions regexp and match, with two or three
// arguments, and glob with three, which SQLite calls for X REGEXP Y, X MATCH Y, and X GLOB Y ESCAPE
// Z, with the operands in the order Y, X, Z. SQLite has no regexp of its own, its match is a
// placeholder for virtual tables that fails when it runs, and its glob takes no ESCAPE, so without
// the stubs a statement with these operators does not prepare or does not run. They are for tests
// of how SQLite compiles and evaluates the operators, and only a test's connection may have them:
// they give the operators a meaning that SQLite does not give them.
//
// Each stub is NULL if an argument is NULL. Otherwise it is -1, 0, or 1 as the text of its first
// argument sorts before, the same as, or after the text of its second, byte by byte and a prefix
// first; with a third argument it is 3 times that plus the same order of the second to the third.
// So the value depends on every argument and on their order. The stubs are deterministic and
// innocuous.
func (c *Conn) AddTestFunctions() error {
	if c.db == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if rc := C.s4ql_add_test_functions(c.db); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	return nil
}

// AddTestRandomblob registers, on the connection, randomblob of one argument in place of SQLite's
// own: a function that behaves as SQLite's does, but whose bytes are a pure function of their
// number, as [maragu.dev/s4ql/internal/sqlite/fixedrandom.Fill] gives them, where SQLite's are
// random. The length is the argument as an integer, 1 below 1, and a length above the length limit
// fails with SQLITE_TOOBIG, `string or blob too big`, before anything is allocated, as in SQLite. Only
// a test's connection may have it. Like SQLite's, it is not deterministic, so SQLite computes it at each call.
func (c *Conn) AddTestRandomblob() error {
	if c.db == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if rc := C.s4ql_add_fixed_randomblob(c.db); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	c.randomCounter = nil
	return nil
}

// AddCountingRandomblob registers, on the connection, randomblob of one argument in place of
// SQLite's own: each draw fills the blob with its 1-based draw number, little-endian, repeated
// across the blob, so every draw differs and its order is visible. [Conn.TestRandomDrawn] reports
// the number of draws and total bytes produced since this call. Only a test's connection may have
// it. Like SQLite's, it is innocuous and not deterministic.
func (c *Conn) AddCountingRandomblob() error {
	if c.db == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	var counter *C.s4ql_random_counter
	if rc := C.s4ql_add_counting_randomblob(c.db, &counter); rc != C.SQLITE_OK {
		return errorFromConn(c.db, rc)
	}
	c.randomCounter = counter
	return nil
}

// TestRandomDrawn reports the number of draws and total bytes produced by randomblob since the
// last [Conn.AddCountingRandomblob] call on this connection, or (0, 0) if inactive or closed.
func (c *Conn) TestRandomDrawn() (draws, bytes int) {
	if c.db == nil || c.randomCounter == nil {
		return 0, 0
	}
	return int(c.randomCounter.draws), int(c.randomCounter.bytes)
}

// SetLengthLimit of the connection, SQLITE_LIMIT_LENGTH: the largest string or blob, in bytes, that
// it makes. A larger one fails with SQLITE_TOOBIG and "string or blob too big". SQLite lowers a
// limit above its compile-time default, 1,000,000,000, to that default, and one below 30 to 30. n
// must be positive. It fails with SQLITE_MISUSE, and changes nothing, on a closed connection or for
// an n that is not positive, and does not fail otherwise.
func (c *Conn) SetLengthLimit(n int) error {
	if c.db == nil || n <= 0 {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	C.sqlite3_limit(c.db, C.SQLITE_LIMIT_LENGTH, C.int(min(n, math.MaxInt32)))
	return nil
}

// Autocommit reports whether the connection is outside a transaction that BEGIN started, as
// sqlite3_get_autocommit says. A connection also leaves its transaction when SQLite rolls it back
// for an error, such as an I/O error or a full disk, which
// https://sqlite.org/c3ref/get_autocommit.html names: "If certain kinds of errors occur on a
// statement within a multi-statement transaction ... then the transaction might be rolled back
// automatically." It panics on a closed connection.
func (c *Conn) Autocommit() bool {
	if c.db == nil {
		panic("sqlite: connection is closed")
	}
	return C.sqlite3_get_autocommit(c.db) != 0
}

// BrokenForeignKeys reports whether a deferred foreign key is broken in the transaction that is open: a
// row that a statement of it wrote or left has no parent, as sqlite3_db_status counts them with
// SQLITE_DBSTATUS_DEFERRED_FKS. SQLite refuses to commit then. It reads one counter, and no table. It
// panics on a closed connection.
func (c *Conn) BrokenForeignKeys() bool {
	if c.db == nil {
		panic("sqlite: connection is closed")
	}
	var cur, hi C.int
	if C.sqlite3_db_status(c.db, C.SQLITE_DBSTATUS_DEFERRED_FKS, &cur, &hi, 0) != C.SQLITE_OK {
		panic("sqlite: sqlite3_db_status refused SQLITE_DBSTATUS_DEFERRED_FKS")
	}
	return cur != 0
}

// SetProgressPeriod of the connection: the number of instructions of SQLite's virtual machine
// between two looks of [Stmt.StepContext] at its context, which is 10,000 from the open on. A period
// of 1 looks at every jump of the program and once more at the end of each step. It panics for a
// period that is not positive.
func (c *Conn) SetProgressPeriod(n int) {
	if n <= 0 {
		panic("sqlite: progress period not positive")
	}
	c.progress.period = min(n, math.MaxInt32)
}

// Stmt is a prepared statement.
type Stmt struct {
	temp    *C.s4ql_temp_vfs
	refused bool
	stmt    *C.sqlite3_stmt
	// row is true while the most recent step returned a row.
	row bool
	// progress is that of the connection of the statement.
	progress *progress
	// scratch is that of the connection of the statement.
	scratch *scratch
}

// isFinalized reports whether [Stmt.Finalize] has freed the statement.
func (s *Stmt) isFinalized() bool {
	return s.stmt == nil
}

// error for the result code rc of a call on the statement.
func (s *Stmt) error(rc C.int) error {
	if s.stmt == nil {
		return errorFromConn(nil, rc)
	}
	return errorFromConn(C.sqlite3_db_handle(s.stmt), rc)
}

// BindInt64 to the parameter at index i, which counts from 1 as in SQLite. A parameter that is not
// bound is NULL. It fails with SQLITE_RANGE for an index out of range, and with SQLITE_MISUSE on a
// finalized statement.
func (s *Stmt) BindInt64(i int, v int64) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	if rc := C.sqlite3_bind_int64(s.stmt, C.int(i), C.sqlite3_int64(v)); rc != C.SQLITE_OK {
		return s.error(rc)
	}
	return nil
}

// BindText to the parameter at index i, which counts from 1. The text is bound as its bytes, whatever
// they are, also with NUL bytes in it, and the empty text is not NULL. It fails as [Stmt.BindInt64]
// does.
func (s *Stmt) BindText(i int, v string) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	// SQLite copies the bytes before the call returns, so it keeps no pointer into Go memory.
	rc := C.s4ql_bind_text(s.stmt, C.int(i), (*C.char)(unsafe.Pointer(unsafe.StringData(v))), C.sqlite3_uint64(len(v)))
	if rc != C.SQLITE_OK {
		return s.error(rc)
	}
	return nil
}

// BindDouble to the parameter at index i, which counts from 1. The value is bound as SQLite binds a
// double: with its bits as they are, also -0.0 and the infinities, except that a NaN is bound as
// NULL. It fails as [Stmt.BindInt64] does.
func (s *Stmt) BindDouble(i int, v float64) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	if rc := C.sqlite3_bind_double(s.stmt, C.int(i), C.double(v)); rc != C.SQLITE_OK {
		return s.error(rc)
	}
	return nil
}

// BindBlob to the parameter at index i, which counts from 1. The blob is bound as its bytes, and the
// empty blob is not NULL. A nil slice binds the empty blob too, so that BindBlob always binds a blob,
// and [Stmt.BindNull] binds NULL. It fails as [Stmt.BindInt64] does, and with SQLITE_TOOBIG for a blob
// longer than the length limit of the connection.
func (s *Stmt) BindBlob(i int, v []byte) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	// SQLite copies the bytes before the call returns, so it keeps no pointer into Go memory.
	rc := C.s4ql_bind_blob(s.stmt, C.int(i), unsafe.Pointer(unsafe.SliceData(v)), C.sqlite3_uint64(len(v)))
	if rc != C.SQLITE_OK {
		return s.error(rc)
	}
	return nil
}

// BindNull to the parameter at index i, which counts from 1. A parameter is NULL until it is bound,
// and keeps its value over [Stmt.Reset], so this is for a statement that is run again. It fails as
// [Stmt.BindInt64] does.
func (s *Stmt) BindNull(i int) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	if rc := C.sqlite3_bind_null(s.stmt, C.int(i)); rc != C.SQLITE_OK {
		return s.error(rc)
	}
	return nil
}

// Step the statement. It returns true if a row is ready to read, and false when the statement has
// finished. Stepping a statement that has finished, or that failed with anything but SQLITE_BUSY or
// SQLITE_LOCKED, fails with SQLITE_MISUSE, so a statement runs once until it is reset with
// [Stmt.Reset]. After SQLITE_BUSY or SQLITE_LOCKED, SQLite starts the statement again from the
// beginning. It fails with SQLITE_MISUSE on a finalized statement.
//
// It also fails, whatever SQLite's result is, if a read, a write, or a sync of a file of the
// connection failed and SQLite did not report it, as SQLite does not for a read of its rollback or of
// `pragma quick_check`. The error has the result code of the failure. The statement has then still
// done what SQLite's result says, so a COMMIT may have committed. A failure that an earlier call met,
// such as [Stmt.Reset], and gave no error for, fails the next step on the connection.
func (s *Stmt) Step() (bool, error) {
	if s.stmt == nil {
		return false, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	s.row = false
	return s.result(C.sqlite3_step(s.stmt))
}

// progressPeriod is the number of instructions of SQLite's virtual machine between two calls of the
// progress handler in a step of [Stmt.StepContext] on a connection whose period
// [Conn.SetProgressPeriod] did not set, each of which calls Go to look at the Err of the context. A call was measured at about 75 ns on an Apple M4, as much as a few instructions of
// a sort, so the handler adds well under a tenth of a percent to a step, which is too little to
// measure, and a step stops within a period of instructions after its context ends, which is a
// fraction of a millisecond of SQLite's work.
const progressPeriod = 10_000

// StepContext is [Stmt.Step], and ends the step when ctx ends: SQLite looks at ctx.Err every 10,000
// instructions of its virtual machine, or every period that [Conn.SetProgressPeriod] set, and once
// it is not nil, it stops the step, which then fails
// with the error of ctx, [context.Canceled] or [context.DeadlineExceeded]. The statement has then
// failed with SQLITE_INTERRUPT, which [Stmt.Reset] and [Stmt.Finalize] give, and it runs again after
// a reset. A context that has ended before the step stops it at the first look, and a step that
// ends before that gives its result. A context without Done, such as [context.Background], cannot
// end, and the step runs as Step does, as it does for a nil ctx.
//
// SQLite looks only between two instructions, so an instruction that runs long by itself runs to its
// end first. Of the statements that read, the one that matters is the count of every row of a
// table, "select count(*) from t" without WHERE, which SQLite runs in one instruction that reads the
// whole table; a count of a column that is never NULL, such as one of the primary key, gives the
// same number and is stopped. The instructions of a sort are bounded by the memory of the sort, so
// a statement that sorts is stopped within a period of instructions however many rows it sorts.
//
// Only this step runs with the progress handler, so no other step and no other statement on the
// connection is stopped for ctx, before it or after it. A statement that SQLite stops while it
// writes, an insert, an update, or a delete, rolls back the whole transaction of an explicit BEGIN,
// as https://sqlite.org/c3ref/interrupt.html says, so StepContext is for statements that only read:
// SQLite stops one of those, also in an explicit transaction, and the transaction and its writes
// stay. A stop that rolled back the transaction of the connection all the same fails with SQLite's
// error SQLITE_INTERRUPT and not with the error of ctx, so that the error of ctx always means a stop
// that left the transaction as it was.
//
// A step that ends the statement or fails, also after ctx has ended, gives its own result: the end,
// or the error that it failed with. SQLite looks at ctx once more on its way out of a step, if a
// look is due then, and StepContext stops the step there only while the statement still runs, so an
// I/O error that failed the step, and that rolled back the transaction of the connection, is given
// as such. A step that has a row is stopped there, and fails with the error of ctx. So does a COMMIT
// that meets SQLITE_BUSY, whose statement still runs when it returns, so that it gives the error of
// ctx in place of SQLITE_BUSY, with its transaction still open: StepContext is meant for statements
// that read, and a COMMIT goes through [Stmt.Step].
func (s *Stmt) StepContext(ctx context.Context) (bool, error) {
	if s.stmt == nil {
		return false, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	if ctx == nil || ctx.Done() == nil {
		return s.Step()
	}
	s.row = false
	s.progress.ctx = ctx
	var left C.int
	rc := C.s4ql_step_interruptible(s.stmt, C.uintptr_t(s.progress.handle), C.int(s.progress.period), &left)
	s.progress.ctx = nil
	if err := s.interrupted(ctx, rc, left); err != nil {
		return false, err
	}
	return s.result(rc)
}

// interrupted is the error of a step for ctx that gave rc, if SQLite stopped it for ctx, or else nil. left is whether the step
// ended the transaction. A stop for ctx that rolled back the transaction of the connection, as one of a write in an
// explicit transaction does, gives SQLite's error, so that it is not taken for a stop that left
// the transaction as it was.
func (s *Stmt) interrupted(ctx context.Context, rc, left C.int) error {
	if rc != C.SQLITE_INTERRUPT || left != 0 {
		return nil
	}
	if err := unreported(s.temp, rc); err != nil {
		return err
	}
	return ctx.Err()
}

// unreported is the error of a failure of the disk on a file of the connection whose VFS is temp,
// if one is recorded, for a call of SQLite that gave rc and so did not report it: see
// [Stmt.Step]. It takes the record, also if rc itself is such a failure, which is then reported.
func unreported(temp *C.s4ql_temp_vfs, rc C.int) error {
	if temp == nil {
		return nil
	}
	failed := (*int32)(unsafe.Pointer(&temp.failed))
	// Nearly every step finds no failure, so it only loads.
	if atomic.LoadInt32(failed) == 0 {
		return nil
	}
	return unreportedError(ResultCode(atomic.SwapInt32(failed, 0)), ResultCode(rc))
}

// result of a step that gave rc.
func (s *Stmt) result(rc C.int) (bool, error) {
	if err := unreported(s.temp, rc); err != nil {
		return false, err
	}
	switch rc {
	case C.SQLITE_ROW:
		s.row = true
		return true, nil
	case C.SQLITE_DONE:
		return false, nil
	default:
		if C.s4ql_temp_refused(s.temp) != 0 && rc == C.S4QL_TEMP_LIMIT {
			s.refused = true
			return false, ErrTempLimit
		}
		return false, s.error(rc)
	}
}

// vmSteps is the number of instructions of SQLite's virtual machine that the statement has run since
// it was prepared.
func (s *Stmt) vmSteps() int {
	s.mustNotBeFinalized()
	return int(C.sqlite3_stmt_status(s.stmt, C.SQLITE_STMTSTATUS_VM_STEP, 0))
}

// Reprepared is how often SQLite has prepared the statement again by itself, inside [Stmt.Step], since it was
// prepared: after a change of the schema, or as [Conn.KeepPlans] says. It panics on a finalized statement.
func (s *Stmt) Reprepared() int {
	s.mustNotBeFinalized()
	return int(C.sqlite3_stmt_status(s.stmt, C.SQLITE_STMTSTATUS_REPREPARE, 0))
}

// ColumnCount of the statement's results, which is 0 for a statement without results. It panics on a
// finalized statement.
func (s *Stmt) ColumnCount() int {
	s.mustNotBeFinalized()
	return int(C.sqlite3_column_count(s.stmt))
}

// ColumnName of the result column at index i, which counts from 0 as in SQLite. It panics on a
// finalized statement and for an index out of range.
func (s *Stmt) ColumnName(i int) string {
	s.mustHaveColumn(i)
	name := C.sqlite3_column_name(s.stmt, C.int(i))
	if name == nil {
		panic("sqlite: out of memory")
	}
	return C.GoString(name)
}

// ColumnDeclType of the result column at index i, which counts from 0: the declared type of the
// column of a table that the result column is, as sqlite3_column_decltype gives it, or "" for a
// result column that is an expression or a column without a type. It panics on a finalized statement
// and for an index out of range.
func (s *Stmt) ColumnDeclType(i int) string {
	s.mustHaveColumn(i)
	return C.GoString(C.sqlite3_column_decltype(s.stmt, C.int(i)))
}

// ColumnType of the value at index i of the current row, which counts from 0. Call it before
// [Stmt.ColumnInt64] and the other functions that read a value, because reading a value as another
// type can convert it, and then its type is undefined. It panics without a current row, which exists
// only while the last step ([Stmt.Step], [Stmt.StepContext], [Stmt.StepRow] or [Stmt.Start]) gave a
// row, and for an index out of range.
func (s *Stmt) ColumnType(i int) Type {
	s.mustHaveRow(i)
	return Type(C.sqlite3_column_type(s.stmt, C.int(i)))
}

// ColumnInt64 reads the value at index i of the current row, which counts from 0, as an integer.
// SQLite converts a value of another type, and NULL reads as 0, so check [Stmt.ColumnType] first. It
// panics without a current row and for an index out of range, as [Stmt.ColumnType] does.
func (s *Stmt) ColumnInt64(i int) int64 {
	s.mustHaveRow(i)
	return int64(C.sqlite3_column_int64(s.stmt, C.int(i)))
}

// ColumnText reads the value at index i of the current row, which counts from 0, as text: the bytes
// of a text value as they are, also with NUL bytes in them. SQLite converts a value of another type,
// and NULL reads as the empty text, so check [Stmt.ColumnType] first. It panics without a current row
// and for an index out of range, as [Stmt.ColumnType] does.
func (s *Stmt) ColumnText(i int) string {
	s.mustHaveRow(i)
	// The length is read after the text, because reading the text can convert the value.
	text := C.sqlite3_column_text(s.stmt, C.int(i))
	n := C.sqlite3_column_bytes(s.stmt, C.int(i))
	if text == nil {
		if C.sqlite3_errcode(C.sqlite3_db_handle(s.stmt)) == C.SQLITE_NOMEM {
			panic("sqlite: out of memory")
		}
		return ""
	}
	return C.GoStringN((*C.char)(unsafe.Pointer(text)), n)
}

// ColumnDouble reads the value at index i of the current row, which counts from 0, as a real: the
// bits of a real value as they are, also -0.0 and the infinities. SQLite converts a value of another
// type, and NULL reads as 0, so check [Stmt.ColumnType] first. It panics without a current row and
// for an index out of range, as [Stmt.ColumnType] does.
func (s *Stmt) ColumnDouble(i int) float64 {
	s.mustHaveRow(i)
	return float64(C.sqlite3_column_double(s.stmt, C.int(i)))
}

// ColumnBlob reads the value at index i of the current row, which counts from 0, as a blob: a copy of
// its bytes, which stays valid after the next step. The empty blob reads as an empty slice that is
// not nil, and NULL as nil. A text reads as its bytes, and SQLite converts a value of another type to
// text first, so check [Stmt.ColumnType] first. It panics without a current row and for an index out
// of range, as [Stmt.ColumnType] does.
func (s *Stmt) ColumnBlob(i int) []byte {
	s.mustHaveRow(i)
	typ := C.sqlite3_column_type(s.stmt, C.int(i))
	if typ == C.SQLITE_NULL {
		return nil
	}
	// The length is read after the bytes, because reading them can convert the value.
	blob := C.sqlite3_column_blob(s.stmt, C.int(i))
	n := C.sqlite3_column_bytes(s.stmt, C.int(i))
	if blob == nil {
		// SQLite gives no pointer for a value of no bytes, and none when memory runs out. A number
		// is never the empty text, so it has no bytes only when memory ran out. The error code of
		// the connection cannot tell, because another call may have set it since the step.
		if n > 0 || typ == C.SQLITE_INTEGER || typ == C.SQLITE_FLOAT {
			panic("sqlite: out of memory")
		}
		return []byte{}
	}
	return C.GoBytes(blob, n)
}

// Run a statement at rest from its start to its end, with args as the values of its first parameters, and give the number of
// its rows. The values of the first row, from column zero on, are read into first, which stays as it is without a row. The
// statement is at rest after it. Run is the calls that bind args, [Stmt.Step] until the end, [Stmt.Row], [Stmt.Reset], and
// [Stmt.ClearBindings], in one call into C while the bytes of args and those of first are few.
//
// It fails as the binds and the steps do, and the statement must be finalized then, and nothing holds for what is in
// first. It panics for more values in first than the statement has columns, if it has a row.
func (s *Stmt) Run(args, first []Value) (int, error) {
	if s.stmt == nil {
		return 0, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	s.row = false
	bound, in, err := s.arguments(args)
	if err != nil {
		return 0, err
	}
	b := s.scratch
	r := C.s4ql_run_first(s.stmt, s.temp, C.int(len(args)-bound), in, b.chars(), C.int(len(first)), b.row(len(first)), b.chars(), C.int(len(b.bytes)))
	return s.ended(r, b.cells, first)
}

// ended is what a run of the statement that ended with r gives, with the values of cells as its first row.
func (s *Stmt) ended(r C.s4ql_ran, cells []C.s4ql_cell, first []Value) (int, error) {
	switch r.stage {
	case C.S4QL_RESTS:
		if r.result != C.SQLITE_OK {
			return 0, s.error(r.result)
		}
		if r.rows > 0 {
			s.scratch.values(cells, first)
		}
		return int(r.rows), nil
	case C.S4QL_BIND:
		return 0, s.error(r.result)
	case C.S4QL_STEP:
		ok, err := s.result(r.result)
		if err == nil {
			panic(fmt.Sprintf("sqlite: a step ended a run with %v", ok))
		}
		return 0, err
	}
	// The row stays where it is, and the statement goes on by the calls that Run stands for.
	s.row = true
	s.Row(0, first)
	rows := 1
	for {
		ok, err := s.Step()
		if err != nil {
			return 0, err
		}
		if !ok {
			return rows, s.rest()
		}
		rows++
	}
}

// RunAll runs statements of the connection that are at rest, one after another, in one call into C while the bytes of
// their first rows are few. It stops at the first that fails, with the error that [Stmt.Run] gives, and after one that
// [Run.Ends] makes the last. It gives the number of the statements that ran without a failure. Those after them have not
// run, but for the one that failed.
func (c *Conn) RunAll(runs []Run) (int, error) {
	b := c.scratch
	n := 0
	for i := range runs {
		s := runs[i].Stmt
		if s.stmt == nil {
			// The statements before it run, as they would one by one.
			for j := range runs[:i+1] {
				var err error
				if runs[j].Rows, err = runs[j].Stmt.Run(nil, runs[j].First); err != nil {
					return j, err
				}
				if runs[j].last() {
					return j + 1, nil
				}
			}
		}
		s.row = false
		n += len(runs[i].First)
	}
	if len(b.running) < len(runs) {
		b.running = make([]C.s4ql_running, max(len(runs), 4))
	}
	for i, run := range runs {
		b.running[i].stmt, b.running[i].n, b.running[i].ends = run.Stmt.stmt, C.int(len(run.First)), 0
		if run.Ends {
			b.running[i].ends, b.running[i].until = 1, C.sqlite3_int64(run.Until)
		}
	}
	cells := b.row(n)
	if len(runs) == 0 {
		return 0, nil
	}
	ran := int(C.s4ql_run_all(c.temp, C.int(len(runs)), &b.running[0], cells, b.chars(), C.int(len(b.bytes))))
	at := 0
	for i := range runs {
		run := &runs[i]
		var err error
		if i < ran {
			run.Rows, err = run.Stmt.ended(b.running[i].ran, b.cells[at:], run.First)
		} else {
			run.Rows, err = run.Stmt.Run(nil, run.First)
		}
		if err != nil {
			return i, err
		}
		if run.last() {
			return i + 1, nil
		}
		at += len(run.First)
	}
	return len(runs), nil
}

// Start a statement at rest, with args as the values of its first parameters: [Stmt.StepContext] followed, if it gives a
// row, by [Stmt.Row] from column zero into row. Without a row the statement is at rest again. It makes one call into C
// while the bytes of args are few. It fails as the binds and the step do, and the statement must be finalized then. Like
// Row, it panics for values beyond the columns.
func (s *Stmt) Start(ctx context.Context, args, row []Value) (bool, error) {
	if s.stmt == nil {
		return false, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	s.row = false
	bound, in, err := s.arguments(args)
	if err != nil {
		return false, err
	}
	var handle C.uintptr_t
	if ctx != nil && ctx.Done() != nil {
		s.progress.ctx, handle = ctx, C.uintptr_t(s.progress.handle)
	}
	b := s.scratch
	r := C.s4ql_start(s.stmt, s.temp, handle, C.int(s.progress.period), C.int(len(args)-bound), in, b.chars(), C.int(len(row)), b.row(len(row)))
	s.progress.ctx = nil
	if r.stage == C.S4QL_BIND {
		return false, s.error(r.result)
	}
	if handle != 0 && r.stage == C.S4QL_STEP {
		if err := s.interrupted(ctx, r.result, r.left); err != nil {
			return false, err
		}
	}
	return s.ran(r, row)
}

// StepRow is [Stmt.Step] followed, if it gives a row, by [Stmt.Row] from column zero into values. After the last row it
// puts the statement at rest, as [Stmt.Reset] and [Stmt.ClearBindings] do. It makes one call into C.
func (s *Stmt) StepRow(values []Value) (bool, error) {
	if s.stmt == nil {
		return s.Step()
	}
	s.row = false
	return s.ran(C.s4ql_step_row(s.stmt, s.temp, C.int(len(values)), s.scratch.row(len(values))), values)
}

// ran is what a call that stepped the statement once gives for r, with the values of its row in values.
func (s *Stmt) ran(r C.s4ql_ran, values []Value) (bool, error) {
	switch r.stage {
	case C.S4QL_RESTS:
		if r.result != C.SQLITE_OK {
			return false, s.error(r.result)
		}
		return false, nil
	case C.S4QL_ROW:
		s.row = true
		s.copyRow(0, int(r.columns), values)
		return true, nil
	}
	return s.result(r.result)
}

// Batch is the memory for the rows that a statement gives several at a time, by [Stmt.StartRows] and [Stmt.StepRows].
// It belongs to one run of a statement at a time.
type Batch struct {
	cells []C.s4ql_cell
	// width is the number of the values of a row, rows that of the rows, and at the place of the next one.
	width, rows, at int
	// stands is whether the statement stands at a row that is not in the batch.
	stands bool
	// long is the one row of the batch if its bytes do not fit in bytes, or nil.
	long  []Value
	bytes [4 << 10]byte
}

// NewBatch that is empty.
func NewBatch() *Batch { return &Batch{} }

// Clear the batch of its rows, so that it holds no memory of them, and of the statement that gave them.
func (b *Batch) Clear() { b.rows, b.at, b.long, b.stands = 0, 0, nil, false }

// Left is the number of the rows that SQLite has stepped to for the batch and that Next has not given.
func (b *Batch) Left() int {
	n := b.rows - b.at
	if b.stands {
		n++
	}
	return n
}

// take the memory of up to most rows of so many values, and give how many rows it has room for.
func (b *Batch) take(width, most int) int {
	// A wide row is read in smaller batches.
	most = max(1, min(most, MaxBatch, 256/max(width, 1)))
	if n := width*most + 1; len(b.cells) < n {
		b.cells = make([]C.s4ql_cell, n)
	}
	b.width, b.rows, b.at, b.long = width, 0, 0, nil
	return most
}

// Next row of the batch into values, which are as many as the batch was read with, or false after the last.
func (b *Batch) Next(values []Value) bool {
	if b.at == b.rows {
		return false
	}
	if b.long != nil {
		copy(values, b.long)
	} else {
		readCells(b.cells[b.at*b.width:], b.bytes[:], values)
	}
	b.at++
	return true
}

// StartRows starts a statement at rest as [Stmt.Start] does, and reads its first rows into b, up to most and to
// [MaxBatch], each as Start reads the first, from column zero to width. It reports whether the statement can have more, which
// [Stmt.StepRows] reads, and else the statement is at rest again. The rows before an error are in b, and come before it.
// ctx ends the first step alone.
func (s *Stmt) StartRows(ctx context.Context, args []Value, b *Batch, width, most int) (bool, error) {
	most = b.take(width, most)
	b.stands = false
	if s.stmt == nil {
		return false, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	s.row = false
	bound, in, err := s.arguments(args)
	if err != nil {
		return false, err
	}
	var handle C.uintptr_t
	if ctx != nil && ctx.Done() != nil {
		s.progress.ctx, handle = ctx, C.uintptr_t(s.progress.handle)
	}
	r := C.s4ql_start_rows(s.stmt, s.temp, handle, C.int(s.progress.period), C.int(len(args)-bound), in, s.scratch.chars(), C.int(width), C.int(most), &b.cells[0], (*C.char)(unsafe.Pointer(&b.bytes[0])), C.int(len(b.bytes)))
	s.progress.ctx = nil
	if r.stage == C.S4QL_BIND {
		return false, s.error(r.result)
	}
	if handle != 0 && r.stage == C.S4QL_STEP && r.rows == 0 {
		if err := s.interrupted(ctx, r.result, r.left); err != nil {
			return false, err
		}
	}
	return s.read(b, r)
}

// StepRows reads the next rows of a statement that [Stmt.StartRows] started into b, as that does. The rows that were in
// b are gone.
func (s *Stmt) StepRows(b *Batch, width, most int) (bool, error) {
	most = b.take(width, most)
	if s.stmt == nil {
		return false, errorFromConn(nil, C.SQLITE_MISUSE)
	}
	s.row = false
	var stands C.int
	if b.stands {
		stands, b.stands = 1, false
	}
	return s.read(b, C.s4ql_step_rows(s.stmt, s.temp, 0, 0, stands, C.int(width), C.int(most), &b.cells[0], (*C.char)(unsafe.Pointer(&b.bytes[0])), C.int(len(b.bytes))))
}

// read is what a call that read rows into b gives for r.
func (s *Stmt) read(b *Batch, r C.s4ql_ran) (bool, error) {
	b.rows = int(r.rows)
	switch r.stage {
	case C.S4QL_RESTS:
		if r.result != C.SQLITE_OK {
			return false, s.error(r.result)
		}
		return false, nil
	case C.S4QL_MORE:
		return true, nil
	case C.S4QL_ROW:
		if b.rows > 0 && int(r.columns) >= b.width {
			b.stands = true
			return true, nil
		}
		b.long, b.rows = make([]Value, b.width), 1
		copyCells(b.cells, 0, int(r.columns), b.long)
		return true, nil
	}
	_, err := s.result(r.result)
	return false, err
}

// arguments puts args where a call into C binds them from, and gives the number of those that it bound already, which is
// all or none, and the others. It binds them itself if their bytes do not fit in the scratch.
func (s *Stmt) arguments(args []Value) (bound int, in *C.s4ql_cell, err error) {
	b := s.scratch
	cells := b.args
	if len(cells) < len(args) {
		cells = make([]C.s4ql_cell, len(args))
		if len(args) <= 1024 {
			// The connection keeps them for the next statement, but not those of an IN of very many values.
			b.args = cells
		}
	}
	at := 0
	for i, v := range args {
		c := &cells[i]
		c._type = C.int(v.Type)
		switch v.Type {
		case TypeInteger:
			c.integer = C.sqlite3_int64(v.Integer)
		case TypeFloat:
			c.real = C.double(v.Real)
		case TypeText, TypeBlob:
			n := len(v.Text)
			if v.Type == TypeBlob {
				n = len(v.Blob)
			}
			if n > len(b.bytes)-at {
				return len(args), &cells[0], s.Bind(args)
			}
			if v.Type == TypeText {
				copy(b.bytes[at:], v.Text)
			} else {
				copy(b.bytes[at:], v.Blob)
			}
			c.bytes, c.size = C.uintptr_t(at), C.int(n)
			at += n
		}
	}
	return 0, &cells[0], nil
}

// scratch is the memory of a connection through which its statements hand values to C and get them back, for one
// call at a time.
type scratch struct {
	args, cells []C.s4ql_cell
	running     []C.s4ql_running
	// bytes of the texts and blobs of the arguments, and then of those of a row. SQLite has copied the first before the
	// second come.
	bytes [4 << 10]byte
}

func newScratch() *scratch {
	return &scratch{args: make([]C.s4ql_cell, 16), cells: make([]C.s4ql_cell, 16)}
}

// chars is the address of the bytes.
func (b *scratch) chars() *C.char { return (*C.char)(unsafe.Pointer(&b.bytes[0])) }

// row gives the cells of a row of n values.
func (b *scratch) row(n int) *C.s4ql_cell {
	if len(b.cells) < n {
		b.cells = make([]C.s4ql_cell, n)
	}
	return &b.cells[0]
}

// values of the cells whose bytes s4ql_run has copied.
func (b *scratch) values(cells []C.s4ql_cell, values []Value) {
	readCells(cells, b.bytes[:], values)
}

// readCells into values, whose bytes s4ql_copy_bytes has copied to bytes.
func readCells(cells []C.s4ql_cell, bytes []byte, values []Value) {
	for i := range values {
		c := &cells[i]
		v := Value{Type: Type(c._type)}
		switch v.Type {
		case TypeInteger:
			v.Integer = int64(c.integer)
		case TypeFloat:
			v.Real = float64(c.real)
		case TypeText:
			v.Text = string(bytes[c.bytes:][:c.size])
		case TypeBlob:
			v.Blob = append([]byte{}, bytes[c.bytes:][:c.size]...)
		}
		values[i] = v
	}
}

// Row reads the values of the current row from the column at index first on into values, each as its own
// type, with a copy of the bytes of a text or a blob. It costs one call of SQLite's library, whatever the
// number of values. It panics without a current row, as [Stmt.ColumnType] does, and for values beyond
// the columns.
func (s *Stmt) Row(first int, values []Value) {
	s.mustNotBeFinalized()
	if !s.row {
		panic("sqlite: no current row")
	}
	if len(values) == 0 {
		return
	}
	have := C.s4ql_row(s.stmt, C.int(first), C.int(len(values)), s.scratch.row(len(values)))
	s.copyRow(first, int(have), values)
}

func (s *Stmt) copyRow(first, have int, values []Value) {
	copyCells(s.scratch.cells, first, have, values)
}

// copyCells of a row of have columns into values, from the column first on, whose bytes are where SQLite has them.
func copyCells(cells []C.s4ql_cell, first, have int, values []Value) {
	if first < 0 || first > have-len(values) {
		panic(fmt.Sprintf("sqlite: %v columns from the index %v on out of range for %v columns", len(values), first, have))
	}
	for i := range values {
		c := &cells[i]
		v := Value{Type: Type(c._type)}
		switch v.Type {
		case TypeInteger:
			v.Integer = int64(c.integer)
		case TypeFloat:
			v.Real = float64(c.real)
		case TypeText, TypeBlob:
			// The bytes are at an address of SQLite's memory, which Go's garbage collector does not look at.
			bytes := *(*unsafe.Pointer)(unsafe.Pointer(&c.bytes))
			// SQLite gives no pointer for a blob of no bytes, and none when memory runs out.
			if bytes == nil && (c.size > 0 || v.Type == TypeText) {
				panic("sqlite: out of memory")
			}
			if v.Type == TypeText {
				v.Text = C.GoStringN((*C.char)(bytes), c.size)
			} else {
				v.Blob = append([]byte{}, unsafe.Slice((*byte)(bytes), c.size)...)
			}
		}
		values[i] = v
	}
}

// Reset the statement, so that it can be stepped again from its beginning. Its parameters keep the
// values that were bound. If the most recent step of the statement failed, Reset returns that error
// again, as SQLite does, and the statement is still reset. It fails with SQLITE_MISUSE on a finalized
// statement.
func (s *Stmt) Reset() error {
	if s.stmt == nil {
		return errorFromConn(nil, C.SQLITE_MISUSE)
	}
	s.row = false
	rc := C.sqlite3_reset(s.stmt)
	refused := s.refused
	s.refused = false
	if refused && rc == C.S4QL_TEMP_LIMIT {
		return ErrTempLimit
	}
	if rc != C.SQLITE_OK {
		return s.error(rc)
	}
	return nil
}

// ClearBindings lets go of the values that are bound to the parameters, which are NULL then. The
// statement must have been reset. It does nothing on a finalized statement.
func (s *Stmt) ClearBindings() {
	if s.stmt != nil {
		C.sqlite3_clear_bindings(s.stmt)
	}
}

// Finalize the statement and free it. If the most recent step of the statement failed, Finalize
// returns that error again, as SQLite does, and the statement is still freed. Finalizing a finalized
// statement does nothing.
func (s *Stmt) Finalize() error {
	if s.stmt == nil {
		return nil
	}
	db := C.sqlite3_db_handle(s.stmt)
	rc := C.sqlite3_finalize(s.stmt)
	s.stmt = nil
	s.row = false
	if s.refused && rc == C.S4QL_TEMP_LIMIT {
		return ErrTempLimit
	}
	if rc != C.SQLITE_OK {
		return errorFromConn(db, rc)
	}
	return nil
}

// MemoryUsed by this copy of SQLite in the whole process, in bytes: what its allocations hold now,
// and the most they held at once since the high-water mark was last reset, by sqlite3_status64 with
// SQLITE_STATUS_MEMORY_USED. With reset, the mark is reset to what they hold now, after it is read.
// Memory that another copy of SQLite in the same process allocates does not count.
func MemoryUsed(reset bool) (used, highwater int64) {
	var cur, hi C.sqlite3_int64
	var r C.int
	if reset {
		r = 1
	}
	if C.sqlite3_status64(C.SQLITE_STATUS_MEMORY_USED, &cur, &hi, r) != C.SQLITE_OK {
		panic("sqlite: sqlite3_status64 refused SQLITE_STATUS_MEMORY_USED")
	}
	return int64(cur), int64(hi)
}

// Version of SQLite, such as 3.55.0.
func Version() string {
	return C.GoString(C.sqlite3_libversion())
}

// SourceID of the SQLite source code: the date and time of its check-in and its SHA3-256 hash.
func SourceID() string {
	return C.GoString(C.sqlite3_sourceid())
}

// Token of SQL text as SQLite's own tokenizer reads it: its type, which is one of the parser's TK_
// codes, and its length in bytes.
type Token struct {
	Type int
	Len  int
}

// Tokenize the SQL text src with SQLite's own tokenizer, sqlite3GetToken, which SQLite's parser reads
// its input with and which no public API of SQLite exposes. It is here so that another tokenizer can
// be checked against it. The types are the parser's TK_ codes, which SQLite's parser generator numbers
// anew for each version, so their names are in the TK_ definitions in c/sqlite3.c and not here.
//
// Like the parser, it reads src up to its first NUL byte, or to its end. The last token is the one
// that starts there: it has the type TK_ILLEGAL and length 0. Every other token is at least one byte
// long, and the tokens cover the bytes before the end without a gap. It panics for a text of 2 GiB
// or more, whose token count may not fit a C int.
func Tokenize(src string) []Token {
	if len(src) >= math.MaxInt32 {
		panic("sqlite: text too long to tokenize")
	}
	z := C.CString(src)
	defer C.free(unsafe.Pointer(z))

	// Every token but the last is at least one byte long, so len(src) + 1 tokens always fit.
	room := len(src) + 1
	types := make([]C.int, room)
	lens := make([]C.sqlite3_int64, room)
	k := C.s4ql_tokenize((*C.uchar)(unsafe.Pointer(z)), &types[0], &lens[0], C.int(room))
	if k < 0 {
		panic("sqlite: tokens of length 0 before the end of the text")
	}

	tokens := make([]Token, k)
	for i := range tokens {
		tokens[i] = Token{Type: int(types[i]), Len: int(lens[i])}
	}
	return tokens
}

// Complete reports whether sql ends a statement, by sqlite3_complete: whether it ends with a
// semicolon that is not inside a string, a name, a comment, or the body of CREATE TRIGGER. The
// sqlite3 shell splits its input into statements with it. It reads sql up to its first NUL byte.
func Complete(sql string) bool {
	z := C.CString(sql)
	defer C.free(unsafe.Pointer(z))
	return C.sqlite3_complete(z) != 0
}

// Keywords of SQL in this build of SQLite, in upper case, as sqlite3_keyword_name gives them.
func Keywords() []string {
	keywords := make([]string, C.sqlite3_keyword_count())
	for i := range keywords {
		var name *C.char
		var n C.int
		if C.sqlite3_keyword_name(C.int(i), &name, &n) != C.SQLITE_OK {
			panic("sqlite: no keyword at an index below sqlite3_keyword_count")
		}
		keywords[i] = C.GoStringN(name, n)
	}
	return keywords
}

// CompileOptions that SQLite was built with, as PRAGMA compile_options reports them, without the
// SQLITE_ prefix.
func CompileOptions() []string {
	var options []string
	for i := C.int(0); ; i++ {
		o := C.sqlite3_compileoption_get(i)
		if o == nil {
			return options
		}
		options = append(options, C.GoString(o))
	}
}

// BindParameterCount of the statement, as sqlite3_bind_parameter_count gives it: the largest number of a
// parameter, or 0 for a statement without one. It panics on a finalized statement.
func (s *Stmt) BindParameterCount() int {
	s.mustNotBeFinalized()
	return int(C.sqlite3_bind_parameter_count(s.stmt))
}

// BindParameterName of the parameter at index i, which counts from 1, as sqlite3_bind_parameter_name gives
// it: with its first character, such as `?2` or `:a`, or "" for a plain ? and for a number that no parameter
// has. It panics on a finalized statement.
func (s *Stmt) BindParameterName(i int) string {
	s.mustNotBeFinalized()
	return C.GoString(C.sqlite3_bind_parameter_name(s.stmt, C.int(i)))
}
