// The function randomblob of SQLite, with bytes that are a pure function of their number in place of
// random ones, for the oracles of tests: see fixedrandom/fixedrandom.go, which gives the same bytes in
// Go. It is included after the declarations of sqlite3.h, by the binding of internal/sqlite, whose
// copy of SQLite has file-local symbols, and by internal/sqlite/crosscheck/mattnrandom, for the copy
// of github.com/mattn/go-sqlite3. Every function here is static, so each includer has its own. It is
// in the directory of the binding, so that the go command rebuilds the binding when it changes.

// s4ql_fixed_bytes fills the n bytes at p with the bytes of a blob of n bytes: byte i is byte i % 8,
// the least significant first, of the number of chunk i / 8, which mixes n and the chunk as
// splitmix64 mixes its state.
static void s4ql_fixed_bytes(sqlite3_int64 n, unsigned char *p) {
	for (sqlite3_int64 chunk = 0; chunk * 8 < n; chunk++) {
		sqlite3_uint64 z = (sqlite3_uint64)n * 0x9E3779B97F4A7C15ULL + (sqlite3_uint64)chunk * 0xD1B54A32D192ED03ULL;
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9ULL;
		z = (z ^ (z >> 27)) * 0x94D049BB133111EBULL;
		z ^= z >> 31;
		for (int i = 0; i < 8 && chunk * 8 + i < n; i++) {
			p[chunk * 8 + i] = (unsigned char)(z >> (8 * i));
		}
	}
}

// s4ql_fixed_randomblob is SQLite's randomBlob, with s4ql_fixed_bytes in place of
// sqlite3_randomness, and SQLite's contextMalloc written out with the public API: the length is the
// argument as an integer, and 1 below 1; a length above the length limit of the connection fails
// with SQLITE_TOOBIG, `string or blob too big`, before anything is allocated.
static void s4ql_fixed_randomblob(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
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
	s4ql_fixed_bytes(n, p);
	sqlite3_result_blob(ctx, p, (int)n, sqlite3_free);
}

// s4ql_add_fixed_randomblob registers s4ql_fixed_randomblob as randomblob of one argument on db, in
// place of SQLite's own. It is not deterministic, as SQLite's is not, so that SQLite computes it at
// each call, where its own would be computed, and never once for a statement.
static int s4ql_add_fixed_randomblob(sqlite3 *db) {
	return sqlite3_create_function_v2(db, "randomblob", 1, SQLITE_UTF8, 0, s4ql_fixed_randomblob, 0, 0, 0);
}
