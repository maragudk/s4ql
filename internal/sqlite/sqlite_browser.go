//go:build js && wasm && s4ql_browser

// This file is the binding for a Go program in a web browser, built with GOOS=js GOARCH=wasm and the
// tag s4ql_browser, which runs the simulation of the storage core on a web page. It gives the API of
// the cgo binding in sqlite.go, as far as the storage core and its tests use it, over the official
// SQLite WebAssembly build from https://sqlite.org/download.html. That build runs as a second
// WebAssembly instance beside Go, and every call goes through syscall/js to the C functions it
// exports, with each string and out parameter copied between the two memories. The page provides
// the build and the JavaScript in the browser directory, and the README there says how.
//
// Where the official build's compile options differ from those of options.h in a way that a
// statement can see, the binding makes up for it where it can:
//
//   - Every connection that [OpenVFS] opens runs PRAGMAs for the page size of 4096 bytes, the page
//     cache of 2000 KiB for the main and the temporary database, foreign keys on, and temporary
//     files on disk, which are SQLite's defaults in the cgo build. The official build has 8192
//     bytes, 16384 KiB, foreign keys off, and temporary files in memory.
//   - The cgo build has SQLITE_OMIT_AUTORESET, so a statement that finished or failed must be
//     reset before it steps again. [Stmt.Step] keeps that rule itself.
//   - The official build does not export sqlite3_close, only sqlite3_close_v2, so [Conn.Close]
//     refuses to close a connection with a statement that is not finalized itself, as
//     sqlite3_close does.
//
// What remains different: the official build has SQLITE_THREADSAFE=0, SQLITE_OMIT_UTF16,
// SQLITE_OMIT_DEPRECATED, SQLITE_USE_URI, and more extensions, such as FTS5 and R*Tree. The VFS is
// the one in browser/vfs.js, not SQLite's unix VFS. The PRAGMAs themselves show: pragma temp_store
// reads 1, where the cgo build reads its default, 0, which means a file there too. And the PRAGMA
// of the page cache reads the schema, so [OpenVFS] reads the database file, and through a VFS of
// faultvfs its reads and locks count against an armed fault, where the cgo binding reads nothing
// before the first statement.
//
// SQLite's C code runs on the one thread of the page, so while it sleeps in its busy handler no
// other goroutine could run, and a goroutine that holds the lock it waits for could never release
// it. The VFS therefore calls the Go function s4qlYield, made here, while it sleeps, and Go's runtime
// runs the goroutines that are ready during that call until all of them wait.

package sqlite

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"sync"
	"syscall/js"
	"unsafe"
)

// Result codes from https://sqlite.org/rescode.html that the binding uses.
const (
	codeOK        = 0
	codeNoMem     = 7
	codeBusy      = 5
	codeLocked    = 6
	codeTooBig    = 18
	codeTempLimit = codeTooBig | (0x534 << 8) // S4QL_TEMP_LIMIT in tempfile.h
	codeRow       = 100
	codeDone      = 101
	limitLength   = 0 // SQLITE_LIMIT_LENGTH
)

// pragmas are the PRAGMAs that every connection runs when it is opened, for the compile options of
// options.h that the official build lacks and a connection can set. The page cache is set for the
// temporary database too, which has a cache of its own, after the temp store, because a change of the
// temp store drops the temporary database.
const pragmas = "pragma page_size = 4096; pragma foreign_keys = on; pragma temp_store = file; " +
	"pragma cache_size = -2000; pragma temp.cache_size = -2000"

// asan, which noasan.go sets, is false for GOOS=js, which has no address sanitizer, so the lookaside
// allocator stays on, as in the cgo binding without -asan.
var _ = asan

func init() {
	// The function is made here, outside any testing/synctest bubble, so that it belongs to none and
	// can run on any goroutine. A function made inside a bubble panics when it is called on a
	// goroutine of another bubble, or of none.
	js.Global().Set("s4qlYield", js.FuncOf(func(js.Value, []js.Value) any { return nil }))
}

// library of SQLite's functions and of the helpers of bridge.js, looked up once.
//
// Every call returns a number, because syscall/js keeps each JavaScript object that reaches Go in a
// table until Go's garbage collector finds the [js.Value] unreachable, and Go's heap grows too little
// per call to make it collect in time: a view of SQLite's memory per call filled the table, which
// holds 2^24 entries, in a loop of SQLite calls. Bytes therefore pass through transfer, one array
// that Go keeps, and which the helpers copyIn and copyOut copy to and from SQLite's memory.
type library struct {
	alloc, copyIn, copyOut, strlen, peek32, bindInt64, columnInt64, bindDouble, columnDouble js.Value

	free, openV2, closeV2, nextStmt, dbFilename, exec, prepareV3, extendedErrcode, errstr, errmsg, errorOffset,
	dbHandle, limit, bindText, bindBlob, bindNull, clearBindings, step, columnCount, columnName, columnType, columnText,
	columnBlob, columnBytes, reset, finalize, libversion, sourceid, complete, keywordCount, keywordName,
	compileoptionGet, status64, dbConfigIP, getAutocommit, dbStatus, stmtStatus, budgetStep, connCall js.Value

	// transfer is a Uint8Array of transferLen bytes. A method uses it only between two calls into
	// JavaScript that cannot call back into Go, so no other goroutine can use it meanwhile.
	transfer    js.Value
	transferLen int
}

var lib = sync.OnceValue(func() *library {
	b := js.Global().Get("s4qlSQLite")
	if b.IsUndefined() {
		panic("sqlite: globalThis.s4qlSQLite is not set; the page must load the SQLite WebAssembly build with bridge.js before Go starts")
	}
	x := b.Get("exports")
	return &library{
		alloc:            b.Get("alloc"),
		copyIn:           b.Get("copyIn"),
		copyOut:          b.Get("copyOut"),
		strlen:           b.Get("strlen"),
		peek32:           b.Get("peek32"),
		bindInt64:        b.Get("bindInt64"),
		columnInt64:      b.Get("columnInt64"),
		bindDouble:       b.Get("bindDouble"),
		columnDouble:     b.Get("columnDouble"),
		free:             x.Get("sqlite3_free"),
		openV2:           x.Get("sqlite3_open_v2"),
		closeV2:          x.Get("sqlite3_close_v2"),
		nextStmt:         x.Get("sqlite3_next_stmt"),
		dbFilename:       x.Get("sqlite3_db_filename"),
		exec:             x.Get("sqlite3_exec"),
		prepareV3:        x.Get("sqlite3_prepare_v3"),
		extendedErrcode:  x.Get("sqlite3_extended_errcode"),
		errstr:           x.Get("sqlite3_errstr"),
		errmsg:           x.Get("sqlite3_errmsg"),
		errorOffset:      x.Get("sqlite3_error_offset"),
		dbHandle:         x.Get("sqlite3_db_handle"),
		limit:            x.Get("sqlite3_limit"),
		bindText:         x.Get("sqlite3_bind_text"),
		bindBlob:         x.Get("sqlite3_bind_blob"),
		bindNull:         x.Get("sqlite3_bind_null"),
		clearBindings:    x.Get("sqlite3_clear_bindings"),
		step:             x.Get("sqlite3_step"),
		budgetStep:       js.Global().Get("s4qlBudgetStep"),
		connCall:         js.Global().Get("s4qlConnCall"),
		columnCount:      x.Get("sqlite3_column_count"),
		columnName:       x.Get("sqlite3_column_name"),
		columnType:       x.Get("sqlite3_column_type"),
		columnText:       x.Get("sqlite3_column_text"),
		columnBlob:       x.Get("sqlite3_column_blob"),
		columnBytes:      x.Get("sqlite3_column_bytes"),
		reset:            x.Get("sqlite3_reset"),
		finalize:         x.Get("sqlite3_finalize"),
		libversion:       x.Get("sqlite3_libversion"),
		sourceid:         x.Get("sqlite3_sourceid"),
		complete:         x.Get("sqlite3_complete"),
		keywordCount:     x.Get("sqlite3_keyword_count"),
		keywordName:      x.Get("sqlite3_keyword_name"),
		compileoptionGet: x.Get("sqlite3_compileoption_get"),
		status64:         x.Get("sqlite3_status64"),
		// The build exports sqlite3_db_config, which is variadic, through a wrapper of its own for
		// the options that take an int and an int*.
		dbConfigIP:    x.Get("sqlite3__wasm_db_config_ip"),
		getAutocommit: x.Get("sqlite3_get_autocommit"),
		dbStatus:      x.Get("sqlite3_db_status"),
		stmtStatus:    x.Get("sqlite3_stmt_status"),
	}
})

// call the function f of SQLite with the arguments, which are integers, and return its result as
// one.
func call(f js.Value, args ...any) int {
	return f.Invoke(args...).Int()
}

// buffer gives transfer with room for n bytes at the least.
func (l *library) buffer(n int) js.Value {
	if n > l.transferLen {
		l.transferLen = max(n, 2*l.transferLen, 64<<10)
		l.transfer = js.Global().Get("Uint8Array").New(l.transferLen)
	}
	return l.transfer
}

// cString copies s into SQLite's memory with a NUL after it, and returns its address, which
// [library.release] frees.
func (l *library) cString(s string) int {
	p := call(l.alloc, len(s))
	if p == 0 {
		panic("sqlite: out of memory")
	}
	if len(s) > 0 {
		js.CopyBytesToJS(l.buffer(len(s)), unsafe.Slice(unsafe.StringData(s), len(s)))
		l.copyIn.Invoke(l.transfer, p, len(s))
	}
	return p
}

// goSlice copies the n bytes at p in SQLite's memory into a slice, which is not nil.
func (l *library) goSlice(p, n int) []byte {
	b := make([]byte, n)
	if n > 0 {
		l.copyOut.Invoke(l.buffer(n), p, n)
		js.CopyBytesToGo(b, l.transfer)
	}
	return b
}

// goBytes copies the n bytes at p in SQLite's memory into a string.
func (l *library) goBytes(p, n int) string {
	if n == 0 {
		return ""
	}
	b := l.goSlice(p, n)
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// goString copies the C string at p in SQLite's memory, without its NUL.
func (l *library) goString(p int) string {
	return l.goBytes(p, call(l.strlen, p))
}

func (l *library) release(p int) {
	l.free.Invoke(p)
}

// errorFromConn for the result code rc of a call on the connection db, which is 0 for none. The
// message is SQLite's message for the most recent failed call on db if that call failed with rc, and
// SQLite's description of rc otherwise.
func errorFromConn(db, rc int) error {
	l := lib()
	if db == 0 || call(l.extendedErrcode, db) != rc {
		return &Error{Code: ResultCode(rc), Message: l.goString(call(l.errstr, rc)), Offset: -1}
	}
	return &Error{Code: ResultCode(rc), Message: l.goString(call(l.errmsg, db)), Offset: call(l.errorOffset, db)}
}

// errorFromCode for the result code rc of a call on no connection, with SQLite's description of rc
// as its message and no offset.
func errorFromCode(rc int) error {
	return errorFromConn(0, rc)
}

// TempBudget counts explicit reservations and the sizes of live files
// in the browser VFS. All run on the page's one thread.
type TempBudget struct{ value js.Value }

// NewTempBudget permits up to limit bytes. The browser's two Wasm heaps
// together cannot hold more than JavaScript's largest exact integer.
func NewTempBudget(limit int64) *TempBudget {
	return &TempBudget{value: js.ValueOf(map[string]any{"remaining": min(limit, 1<<53-1), "files": 0, "peak": 0})}
}

// Reserve n logical bytes. A negative n releases space.
func (b *TempBudget) Reserve(n int64) bool {
	left := b.Remaining()
	if n > left {
		return false
	}
	b.value.Set("remaining", left-n)
	return true
}

// Remaining number of bytes that can be reserved.
func (b *TempBudget) Remaining() int64 { return int64(b.value.Get("remaining").Float()) }

// Peak number of bytes held in disposable files at once.
func (b *TempBudget) Peak() int64 { return int64(b.value.Get("peak").Float()) }

// Conn is a connection to a database.
type Conn struct {
	budget *TempBudget
	temp   js.Value // VFS state shared by this connection's files: see s4qlConnCall in vfs.js.
	// db is the address of the sqlite3 in SQLite's memory, and 0 once the connection is closed.
	db int
}

// openDatabase opens the database file at path through the VFS vfs with the flags of sqlite3_open_v2. Opening
// runs the PRAGMAs for the compile options that the official build lacks, and the PRAGMA for the
// page cache reads the database's schema, so a file that is not a database fails here and not at
// the first statement.
func openDatabase(path, vfs string, flags int, temporary bool) (*Conn, error) {
	if temporary {
		// The browser VFS keeps temporary files in memory, so the anchor
		// names no file in its file system.
		path = ""
	}
	l := lib()
	cpath := l.cString(path)
	defer l.release(cpath)
	cvfs := 0
	if vfs != "" {
		cvfs = l.cString(vfs)
		defer l.release(cvfs)
	}
	out := call(l.alloc, 4)
	if out == 0 {
		panic("sqlite: out of memory")
	}
	defer l.release(out)

	temp := js.ValueOf(map[string]any{"refused": false, "failed": 0})
	rc := call(l.connCall, temp, l.openV2, cpath, out, flags, cvfs)
	db := call(l.peek32, out)
	if rc == codeOK {
		copts := l.cString(pragmas)
		rc = call(l.connCall, temp, l.exec, db, copts, 0, 0, 0)
		l.release(copts)
	}
	if rc != codeOK {
		err := errorFromConn(db, rc)
		// The handle is allocated even when opening fails, unless memory ran out.
		l.closeV2.Invoke(db)
		return nil, err
	}
	return &Conn{db: db, temp: temp}, nil
}

// unreported is the error of a failure of the disk on a file of the connection, if one is recorded,
// for a call of SQLite that gave rc and so did not report it: see [Stmt.Step]. It takes the record,
// also if rc itself is such a failure, which is then reported.
func (c *Conn) unreported(rc int) error {
	failed := c.temp.Get("failed").Int()
	if failed == 0 {
		return nil
	}
	c.temp.Set("failed", 0)
	return unreportedError(ResultCode(failed), ResultCode(rc))
}

// Close the connection. It fails with SQLITE_BUSY, and leaves the connection open, if any statement
// prepared on it is not finalized. Closing a closed connection does nothing.
func (c *Conn) Close() error {
	if c.db == 0 {
		return nil
	}
	l := lib()
	// sqlite3_close_v2 would close a connection with statements that are not finalized later, when
	// the last of them is, so the refusal of sqlite3_close is made here.
	if call(l.nextStmt, c.db, 0) != 0 {
		return &Error{Code: codeBusy, Message: "unable to close due to unfinalized statements or unfinished backups", Offset: -1}
	}
	if rc := call(l.closeV2, c.db); rc != codeOK {
		return errorFromConn(c.db, rc)
	}
	c.db = 0
	return nil
}

// PrepareFirst prepares the first SQL statement of sql, and gives it with its tail: the offset of the
// first byte after it. Unlike [Conn.Prepare], it accepts anything after the first statement. If the
// text has no statement, the statement is nil and there is no error. On an error the tail is where
// SQLite's parser stopped reading, or -1 when SQLite did not parse the text at all.
func (c *Conn) PrepareFirst(sql string) (*Stmt, int, error) {
	if c.db == 0 {
		return nil, -1, errorFromConn(0, codeMisuse)
	}
	if len(sql) > math.MaxInt32 {
		return nil, -1, &Error{Code: codeTooBig, Message: "statement too long", Offset: -1}
	}

	l := lib()
	csql := l.cString(sql)
	defer l.release(csql)
	// The statement at out and the end of the statement at out + 4, both 0 until SQLite sets them.
	out := call(l.alloc, 8)
	if out == 0 {
		panic("sqlite: out of memory")
	}
	defer l.release(out)

	rc := call(l.connCall, c.temp, l.prepareV3, c.db, csql, len(sql), 0, out, out+4)
	stmt, end := call(l.peek32, out), call(l.peek32, out+4)
	tail := -1
	if end != 0 {
		tail = end - csql
	}
	if rc != codeOK {
		if err := c.unreported(rc); err != nil {
			return nil, tail, err
		}
		return nil, tail, errorFromConn(c.db, rc)
	}
	if stmt == 0 {
		return nil, tail, nil
	}
	prepared.Add(1)
	return &Stmt{stmt: stmt, db: c.db, conn: c}, tail, nil
}

// NoCheckpointOnClose for the connection from now on, SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE. Without
// it, the close of the last connection to a database in WAL mode checkpoints the write-ahead log
// into the database file and, if that succeeds, deletes the log. With it on the connection that
// closes last, the close copies nothing and the log stays, so that the next open recovers from it.
// It fails with SQLITE_MISUSE on a closed connection.
func (c *Conn) NoCheckpointOnClose() error {
	if c.db == 0 {
		return errorFromConn(0, codeMisuse)
	}
	// 1006 is SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE.
	if rc := call(lib().dbConfigIP, c.db, 1006, 1, 0); rc != codeOK {
		return errorFromConn(c.db, rc)
	}
	return nil
}

// KeepPlans is that of the cgo binding: SQLITE_DBCONFIG_ENABLE_QPSG.
func (c *Conn) KeepPlans() error {
	if c.db == 0 {
		return errorFromConn(0, codeMisuse)
	}
	// 1007 is SQLITE_DBCONFIG_ENABLE_QPSG.
	if rc := call(lib().dbConfigIP, c.db, 1007, 1, 0); rc != codeOK {
		return errorFromConn(c.db, rc)
	}
	return nil
}

// Checkpoint is that of the cgo binding, by the pragma: the official build does not export
// sqlite3_wal_checkpoint_v2.
func (c *Conn) Checkpoint(mode CheckpointMode) (Checkpoint, error) {
	if c.db == 0 {
		return Checkpoint{}, errorFromConn(0, codeMisuse)
	}
	s, err := c.Prepare("pragma main.wal_checkpoint(" + map[CheckpointMode]string{CheckpointNoop: "noop", CheckpointPassive: "passive"}[mode] + ")")
	if err != nil {
		return Checkpoint{}, err
	}
	if _, err := s.Step(); err != nil {
		_ = s.Finalize()
		return Checkpoint{}, err
	}
	answer := Checkpoint{Busy: s.ColumnInt64(0) != 0, Log: int(s.ColumnInt64(1)), Copied: int(s.ColumnInt64(2))}
	return answer, s.Finalize()
}

// SetLengthLimit of the connection, SQLITE_LIMIT_LENGTH: the largest string or blob, in bytes, that
// it makes. n must be positive. It fails with SQLITE_MISUSE, and changes nothing, on a closed
// connection or for an n that is not positive, and does not fail otherwise.
func (c *Conn) SetLengthLimit(n int) error {
	if c.db == 0 || n <= 0 {
		return errorFromConn(0, codeMisuse)
	}
	lib().limit.Invoke(c.db, limitLength, min(n, math.MaxInt32))
	return nil
}

// Autocommit reports whether the connection is outside a transaction that BEGIN started, as
// sqlite3_get_autocommit says. A connection also leaves its transaction when SQLite rolls it back
// for an error, such as an I/O error or a full disk, which
// https://sqlite.org/c3ref/get_autocommit.html names. It panics on a closed connection.
func (c *Conn) Autocommit() bool {
	if c.db == 0 {
		panic("sqlite: connection is closed")
	}
	return call(lib().getAutocommit, c.db) != 0
}

// BrokenForeignKeys reports whether a deferred foreign key is broken in the transaction that is open: a
// row that a statement of it wrote or left has no parent, as sqlite3_db_status counts them with
// SQLITE_DBSTATUS_DEFERRED_FKS. SQLite refuses to commit then. It reads one counter, and no table. It
// panics on a closed connection.
func (c *Conn) BrokenForeignKeys() bool {
	if c.db == 0 {
		panic("sqlite: connection is closed")
	}
	const deferredFKs = 10 // SQLITE_DBSTATUS_DEFERRED_FKS
	l := lib()
	out := call(l.alloc, 8)
	if out == 0 {
		panic("sqlite: out of memory")
	}
	defer l.release(out)
	if call(l.dbStatus, c.db, deferredFKs, out, out+4, 0) != codeOK {
		panic("sqlite: sqlite3_db_status refused SQLITE_DBSTATUS_DEFERRED_FKS")
	}
	return call(l.peek32, out) != 0
}

// SetProgressPeriod is that of the cgo binding, and changes nothing: [Stmt.StepContext] installs no
// progress handler here. It panics for a period that is not positive, as the cgo binding does.
func (c *Conn) SetProgressPeriod(n int) {
	if n <= 0 {
		panic("sqlite: progress period not positive")
	}
}

// Stmt is a prepared statement.
type Stmt struct {
	conn    *Conn
	refused bool
	// stmt is the address of the sqlite3_stmt in SQLite's memory, and 0 once it is finalized, and db
	// that of its connection.
	stmt, db int
	// row is true while the most recent step returned a row.
	row bool
	// halted is true when the most recent step finished the statement or failed with anything but
	// SQLITE_BUSY or SQLITE_LOCKED, until the statement is reset.
	halted bool
}

// isFinalized reports whether [Stmt.Finalize] has freed the statement.
func (s *Stmt) isFinalized() bool {
	return s.stmt == 0
}

// BindInt64 to the parameter at index i, which counts from 1 as in SQLite. A parameter that is not
// bound is NULL. It fails with SQLITE_RANGE for an index out of range, and with SQLITE_MISUSE on a
// finalized statement.
func (s *Stmt) BindInt64(i int, v int64) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	// A Number holds an integer exactly up to 2^53 in size, and larger ones go as decimal text.
	var arg any = v
	if v > 1<<53-1 || v < -(1<<53-1) {
		arg = strconv.FormatInt(v, 10)
	}
	if rc := call(lib().bindInt64, s.stmt, i, arg); rc != codeOK {
		return errorFromConn(s.db, rc)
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
	if len(v) > math.MaxInt32 {
		return errorFromConn(s.db, codeTooBig)
	}
	l := lib()
	p := l.cString(v)
	defer l.release(p)
	// SQLITE_TRANSIENT, -1, makes SQLite copy the bytes before the call returns.
	if rc := call(l.bindText, s.stmt, i, p, len(v), -1); rc != codeOK {
		return errorFromConn(s.db, rc)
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
	// The value goes as its bytes, because syscall/js turns -0.0 into 0 on its way to a Number.
	l := lib()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], math.Float64bits(v))
	js.CopyBytesToJS(l.buffer(len(b)), b[:])
	if rc := call(l.bindDouble, s.stmt, i, l.transfer); rc != codeOK {
		return errorFromConn(s.db, rc)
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
	if len(v) > math.MaxInt32 {
		return errorFromConn(s.db, codeTooBig)
	}
	l := lib()
	// The copy in SQLite's memory has a byte more than the blob, so its address is not 0 even for the
	// empty blob, which sqlite3_bind_blob would bind as NULL.
	p := l.cString(unsafe.String(unsafe.SliceData(v), len(v)))
	defer l.release(p)
	// SQLITE_TRANSIENT, -1, makes SQLite copy the bytes before the call returns.
	if rc := call(l.bindBlob, s.stmt, i, p, len(v), -1); rc != codeOK {
		return errorFromConn(s.db, rc)
	}
	return nil
}

// BindNull to the parameter at index i, which counts from 1. It fails as [Stmt.BindInt64] does.
func (s *Stmt) BindNull(i int) error {
	if err := s.checkBind(i); err != nil {
		return err
	}
	if rc := call(lib().bindNull, s.stmt, i); rc != codeOK {
		return errorFromConn(s.db, rc)
	}
	return nil
}

// Step the statement. It returns true if a row is ready to read, and false when the statement has
// finished. Stepping a statement that has finished, or that failed with anything but SQLITE_BUSY or
// SQLITE_LOCKED, fails with SQLITE_MISUSE, so a statement runs once until it is reset with
// [Stmt.Reset]. It fails with SQLITE_MISUSE on a finalized statement.
//
// It also fails, whatever SQLite's result is, if a read, a write, or a sync of a file of the
// connection failed and SQLite did not report it, as SQLite does not for a read of its rollback or of
// `pragma quick_check`. The error has the result code of the failure. The statement has then still
// done what SQLite's result says, so a COMMIT may have committed. A failure that an earlier call met,
// such as [Stmt.Reset], and gave no error for, fails the next step on the connection.
func (s *Stmt) Step() (bool, error) {
	if s.stmt == 0 {
		return false, errorFromConn(0, codeMisuse)
	}
	s.row = false
	// SQLite with SQLITE_OMIT_AUTORESET refuses this step without changing the error of the
	// connection, as errorFromConn reads it.
	if s.halted {
		return false, errorFromConn(s.db, codeMisuse)
	}
	budget := js.Null()
	if b := s.conn.budget; b != nil {
		budget = b.value
	}
	rc := call(lib().budgetStep, lib().step, s.stmt, s.conn.temp, budget)
	if rc < 0 {
		// A failure of the disk is recorded, which SQLite may not have reported.
		rc = -rc
		if err := s.conn.unreported(rc); err != nil {
			s.halted = rc != codeRow && rc != codeBusy && rc != codeLocked
			return false, err
		}
	}
	switch rc {
	case codeRow:
		s.row = true
		return true, nil
	case codeDone:
		s.halted = true
		return false, nil
	default:
		refused := s.conn.temp.Get("refused").Bool()
		s.conn.temp.Set("refused", false)
		if refused && rc == codeTempLimit {
			s.refused, s.halted = true, true
			return false, ErrTempLimit
		}
		if p := ResultCode(rc).Primary(); p != codeBusy && p != codeLocked {
			s.halted = true
		}
		return false, errorFromConn(s.db, rc)
	}
}

// StepContext is [Stmt.Step], and does not interrupt the step: unlike the cgo binding, it installs no
// progress handler, and a step runs to its end whether or not ctx ends, also a step that sorts many
// rows. SQLite runs on the one thread of the page, where the only goroutines that run during a step,
// and could end ctx, are those of the yields of the VFS. A handler would have to call Go every so
// many instructions, and Go's runtime runs every goroutine that is ready during each such call, so
// goroutines of the simulation would run in the middle of a step, and could call SQLite there.
func (s *Stmt) StepContext(_ context.Context) (bool, error) {
	return s.Step()
}

// ColumnCount of the statement's results, which is 0 for a statement without results. It panics on a
// finalized statement.
func (s *Stmt) ColumnCount() int {
	s.mustNotBeFinalized()
	return call(lib().columnCount, s.stmt)
}

// ColumnName of the result column at index i, which counts from 0 as in SQLite. It panics on a
// finalized statement and for an index out of range.
func (s *Stmt) ColumnName(i int) string {
	s.mustHaveColumn(i)
	l := lib()
	name := call(l.columnName, s.stmt, i)
	if name == 0 {
		panic("sqlite: out of memory")
	}
	return l.goString(name)
}

// ColumnType of the value at index i of the current row, which counts from 0. Call it before
// [Stmt.ColumnInt64] and the other functions that read a value, because reading a value as another
// type can convert it. It panics without a
// current row and for an index out of range.
func (s *Stmt) ColumnType(i int) Type {
	s.mustHaveRow(i)
	return Type(call(lib().columnType, s.stmt, i))
}

// ColumnInt64 reads the value at index i of the current row, which counts from 0, as an integer.
// SQLite converts a value of another type, and NULL reads as 0. It panics without a current row and
// for an index out of range.
func (s *Stmt) ColumnInt64(i int) int64 {
	s.mustHaveRow(i)
	v := lib().columnInt64.Invoke(s.stmt, i)
	if v.Type() == js.TypeNumber {
		return int64(v.Float())
	}
	n, err := strconv.ParseInt(v.String(), 10, 64)
	if err != nil {
		panic(fmt.Sprintf("sqlite: integer from SQLite: %v", err))
	}
	return n
}

// ColumnText reads the value at index i of the current row, which counts from 0, as text: the bytes
// of a text value as they are, also with NUL bytes in them. SQLite converts a value of another type,
// and NULL reads as the empty text. It panics without a current row and for an index out of range.
func (s *Stmt) ColumnText(i int) string {
	s.mustHaveRow(i)
	l := lib()
	// The length is read after the text, because reading the text can convert the value.
	text := call(l.columnText, s.stmt, i)
	n := call(l.columnBytes, s.stmt, i)
	if text == 0 {
		if call(l.extendedErrcode, call(l.dbHandle, s.stmt))&0xff == codeNoMem {
			panic("sqlite: out of memory")
		}
		return ""
	}
	return l.goBytes(text, n)
}

// ColumnDouble reads the value at index i of the current row, which counts from 0, as a real: the
// bits of a real value as they are, also -0.0 and the infinities. SQLite converts a value of another
// type, and NULL reads as 0. It panics without a current row and for an index out of range.
func (s *Stmt) ColumnDouble(i int) float64 {
	s.mustHaveRow(i)
	// The value comes as its bytes, because syscall/js turns -0.0 into 0 on its way from a Number.
	l := lib()
	l.columnDouble.Invoke(s.stmt, i, l.buffer(8))
	var b [8]byte
	js.CopyBytesToGo(b[:], l.transfer)
	return math.Float64frombits(binary.LittleEndian.Uint64(b[:]))
}

// ColumnBlob reads the value at index i of the current row, which counts from 0, as a blob: a copy of
// its bytes, which stays valid after the next step. The empty blob reads as an empty slice that is
// not nil, and NULL as nil. A text reads as its bytes, and SQLite converts a value of another type to
// text first. It panics without a current row and for an index out of range.
func (s *Stmt) ColumnBlob(i int) []byte {
	s.mustHaveRow(i)
	l := lib()
	typ := Type(call(l.columnType, s.stmt, i))
	if typ == TypeNull {
		return nil
	}
	// The length is read after the bytes, because reading them can convert the value.
	blob := call(l.columnBlob, s.stmt, i)
	n := call(l.columnBytes, s.stmt, i)
	if blob == 0 {
		// SQLite gives no pointer for a value of no bytes, and none when memory runs out. A number
		// is never the empty text, so it has no bytes only when memory ran out. The error code of
		// the connection cannot tell, because another call may have set it since the step.
		if n > 0 || typ == TypeInteger || typ == TypeFloat {
			panic("sqlite: out of memory")
		}
		return []byte{}
	}
	return l.goSlice(blob, n)
}

// StepRow is [Stmt.Step] followed, if it gives a row, by [Stmt.Row] from column zero into values. After the last row it puts the statement at
// rest, as [Stmt.Reset] and [Stmt.ClearBindings] do.
func (s *Stmt) StepRow(values []Value) (bool, error) {
	ok, err := s.Step()
	if err != nil {
		return false, err
	}
	if !ok {
		return false, s.rest()
	}
	s.Row(0, values)
	return true, nil
}

// Run is that of the cgo binding, by a call for each of the calls that it stands for.
func (s *Stmt) Run(args, first []Value) (int, error) {
	if err := s.Bind(args); err != nil {
		return 0, err
	}
	for rows := 0; ; rows++ {
		ok, err := s.Step()
		if err != nil {
			return 0, err
		}
		if !ok {
			return rows, s.rest()
		}
		if rows == 0 && len(first) > 0 {
			s.Row(0, first)
		}
	}
}

// RunAll is that of the cgo binding, by a [Stmt.Run] for each statement.
func (c *Conn) RunAll(runs []Run) (int, error) {
	for i := range runs {
		var err error
		if runs[i].Rows, err = runs[i].Stmt.Run(nil, runs[i].First); err != nil {
			return i, err
		}
		if runs[i].last() {
			return i + 1, nil
		}
	}
	return len(runs), nil
}

// Start is that of the cgo binding, by a call for each of the calls that it stands for.
func (s *Stmt) Start(ctx context.Context, args, row []Value) (bool, error) {
	if err := s.Bind(args); err != nil {
		return false, err
	}
	ok, err := s.StepContext(ctx)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, s.rest()
	}
	s.Row(0, row)
	return true, nil
}

// Batch is that of the cgo binding. It holds one row at a time.
type Batch struct {
	row  []Value
	full bool
}

// NewBatch that is empty.
func NewBatch() *Batch { return &Batch{} }

// Clear the batch of its rows, so that it holds no memory of them.
func (b *Batch) Clear() { b.row, b.full = nil, false }

// Next is that of the cgo binding.
func (b *Batch) Next(values []Value) bool {
	if !b.full {
		return false
	}
	copy(values, b.row)
	b.full = false
	return true
}

// Left is that of the cgo binding.
func (b *Batch) Left() int {
	if b.full {
		return 1
	}
	return 0
}

// StartRows is that of the cgo binding, by a [Stmt.Start].
func (s *Stmt) StartRows(ctx context.Context, args []Value, b *Batch, width, _ int) (bool, error) {
	b.row = make([]Value, width)
	var err error
	b.full, err = s.Start(ctx, args, b.row)
	return b.full, err
}

// StepRows is that of the cgo binding, by a [Stmt.StepRow].
func (s *Stmt) StepRows(b *Batch, width, _ int) (bool, error) {
	b.row = make([]Value, width)
	var err error
	b.full, err = s.StepRow(b.row)
	return b.full, err
}

// Row reads the values of the current row from the column at index first on into values, each as its own
// type, with a copy of the bytes of a text or a blob. It panics without a current row, which exists only
// while the last step ([Stmt.Step], [Stmt.StepContext] or [Stmt.StepRow]) gave a row, and for values
// beyond the columns.
func (s *Stmt) Row(first int, values []Value) {
	s.mustNotBeFinalized()
	if !s.row {
		panic("sqlite: no current row")
	}
	if have := s.ColumnCount(); first < 0 || first+len(values) > have {
		panic(fmt.Sprintf("sqlite: %v columns from the index %v on out of range for %v columns", len(values), first, have))
	}
	for i := range values {
		v := Value{Type: s.ColumnType(first + i)}
		switch v.Type {
		case TypeInteger:
			v.Integer = s.ColumnInt64(first + i)
		case TypeFloat:
			v.Real = s.ColumnDouble(first + i)
		case TypeText:
			v.Text = s.ColumnText(first + i)
		case TypeBlob:
			v.Blob = s.ColumnBlob(first + i)
		}
		values[i] = v
	}
}

// Reprepared is that of the cgo binding, by sqlite3_stmt_status.
func (s *Stmt) Reprepared() int {
	s.mustNotBeFinalized()
	const reprepare = 5 // SQLITE_STMTSTATUS_REPREPARE
	return call(lib().stmtStatus, s.stmt, reprepare, 0)
}

// Reset the statement, so that it can be stepped again from its beginning. Its parameters keep the
// values that were bound. If the most recent step of the statement failed, Reset returns that error
// again, as SQLite does, and the statement is still reset. It fails with SQLITE_MISUSE on a finalized
// statement.
func (s *Stmt) Reset() error {
	if s.stmt == 0 {
		return errorFromConn(0, codeMisuse)
	}
	s.row = false
	s.halted = false
	rc := call(lib().reset, s.stmt)
	refused := s.refused
	s.refused = false
	if refused && rc == codeTempLimit {
		return ErrTempLimit
	}
	if rc != codeOK {
		return errorFromConn(s.db, rc)
	}
	return nil
}

// ClearBindings lets go of the values that are bound to the parameters, which are NULL then. The
// statement must have been reset. It does nothing on a finalized statement.
func (s *Stmt) ClearBindings() {
	if s.stmt != 0 {
		call(lib().clearBindings, s.stmt)
	}
}

// Finalize the statement and free it. If the most recent step of the statement failed, Finalize
// returns that error again, as SQLite does, and the statement is still freed. Finalizing a finalized
// statement does nothing.
func (s *Stmt) Finalize() error {
	if s.stmt == 0 {
		return nil
	}
	rc := call(lib().finalize, s.stmt)
	s.stmt = 0
	s.row = false
	s.halted = false
	if s.refused && rc == codeTempLimit {
		return ErrTempLimit
	}
	if rc != codeOK {
		return errorFromConn(s.db, rc)
	}
	return nil
}

// MemoryUsed by SQLite, in bytes: what its allocations hold now, and the most they held at once
// since the high-water mark was last reset, by sqlite3_status64 with SQLITE_STATUS_MEMORY_USED.
// With reset, the mark is reset to what they hold now, after it is read.
func MemoryUsed(reset bool) (used, highwater int64) {
	l := lib()
	out := call(l.alloc, 16)
	if out == 0 {
		panic("sqlite: out of memory")
	}
	defer l.release(out)
	r := 0
	if reset {
		r = 1
	}
	const memoryUsed = 0 // SQLITE_STATUS_MEMORY_USED
	if call(l.status64, memoryUsed, out, out+8, r) != codeOK {
		panic("sqlite: sqlite3_status64 refused SQLITE_STATUS_MEMORY_USED")
	}
	// Each value is a little-endian 64-bit integer, read as two 32-bit halves.
	at := func(p int) int64 {
		return int64(call(l.peek32, p+4))<<32 | int64(uint32(call(l.peek32, p)))
	}
	return at(out), at(out + 8)
}

// Version of SQLite, such as 3.55.0.
func Version() string {
	l := lib()
	return l.goString(call(l.libversion))
}

// SourceID of the SQLite source code: the date and time of its check-in and its SHA3-256 hash.
func SourceID() string {
	l := lib()
	return l.goString(call(l.sourceid))
}

// Complete reports whether sql ends a statement, by sqlite3_complete. It reads sql up to its first
// NUL byte.
func Complete(sql string) bool {
	l := lib()
	p := l.cString(sql)
	defer l.release(p)
	return call(l.complete, p) != 0
}

// Keywords of SQL in this build of SQLite, in upper case, as sqlite3_keyword_name gives them.
func Keywords() []string {
	l := lib()
	// The name at out and its length at out + 4.
	out := call(l.alloc, 8)
	if out == 0 {
		panic("sqlite: out of memory")
	}
	defer l.release(out)
	keywords := make([]string, call(l.keywordCount))
	for i := range keywords {
		if call(l.keywordName, i, out, out+4) != codeOK {
			panic("sqlite: no keyword at an index below sqlite3_keyword_count")
		}
		keywords[i] = l.goBytes(call(l.peek32, out), call(l.peek32, out+4))
	}
	return keywords
}

// CompileOptions that SQLite was built with, as PRAGMA compile_options reports them, without the
// SQLITE_ prefix. They are those of the official build, not those of options.h.
func CompileOptions() []string {
	l := lib()
	var options []string
	for i := 0; ; i++ {
		o := call(l.compileoptionGet, i)
		if o == 0 {
			return options
		}
		options = append(options, l.goString(o))
	}
}

// Filename of the main database as resolved by the VFS.
func (c *Conn) Filename() string {
	if c.db == 0 {
		return ""
	}
	l := lib()
	return l.goString(call(l.dbFilename, c.db, 0))
}
