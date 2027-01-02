package sqlite

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
)

// Result codes from https://sqlite.org/rescode.html that the shared helpers use.
const (
	codeMisuse = 21 // SQLITE_MISUSE
	codeRange  = 25 // SQLITE_RANGE
	codeIOErr  = 10 // SQLITE_IOERR
	codeFull   = 13 // SQLITE_FULL
)

// ResultCode is an extended result code from SQLite, as listed on https://sqlite.org/rescode.html.
type ResultCode int

// Primary result code, which is the lowest 8 bits of the extended result code.
func (c ResultCode) Primary() ResultCode {
	return c & 0xff
}

// Error from SQLite, with its extended result code, its message, and the byte offset in the SQL text
// of the token that the message names.
type Error struct {
	Code    ResultCode
	Message string
	// Offset in bytes, from the start of the SQL text, of the token that the message names, as
	// sqlite3_error_offset gives it. It is -1 when SQLite has none: for a message that names no token,
	// such as "incomplete input", and for an error that is not about SQL text.
	Offset int
}

func (e *Error) Error() string {
	return fmt.Sprintf("sqlite: %v (code %v)", e.Message, e.Code)
}

// unreportedError of failed, the recorded result code of a read, a write, or a sync of a file of a
// connection that failed, for a call of SQLite that gave the result code rc. It is nil if rc is an I/O
// error or a full disk itself, since SQLite then reported a failure.
func unreportedError(failed, rc ResultCode) error {
	if p := rc.Primary(); p == codeIOErr || p == codeFull {
		return nil
	}
	message := "disk I/O error"
	if failed.Primary() == codeFull {
		message = "database or disk is full"
	}
	return &Error{Code: failed, Message: message + ", which SQLite did not report", Offset: -1}
}

// The flags of sqlite3_open_v2 that the opens use.
const (
	openReadWrite          = 0x2        // SQLITE_OPEN_READWRITE
	openCreate             = 0x4        // SQLITE_OPEN_CREATE
	openExtendedResultCode = 0x02000000 // SQLITE_OPEN_EXRESCODE
)

// Open the database file at path for reading and writing, creating it if it does not exist. The path
// ":memory:" opens a new in-memory database, and "" opens a new temporary database that is deleted
// when it is closed, which in the cgo build is on disk. Extended result codes are enabled.
func Open(path string) (*Conn, error) {
	return OpenVFS(path, "")
}

// OpenVFS is [Open] through the VFS registered under the name vfs, or through SQLite's default VFS
// if vfs is empty, which in the browser build is the VFS of browser/vfs.js. In the browser build,
// opening runs the PRAGMAs for the compile options that the official build lacks, and the PRAGMA for
// the page cache reads the database's schema, so a file that is not a database fails here and not at
// the first statement.
func OpenVFS(path, vfs string) (*Conn, error) {
	return open(path, vfs, openReadWrite|openCreate|openExtendedResultCode, false)
}

// OpenTempVFS opens a private temporary database through vfs.
// The cgo build spills beside path. The browser keeps the database in memory.
// The anchor path need not exist.
func OpenTempVFS(path, vfs string) (*Conn, error) {
	if path == "" || path == ":memory:" {
		return nil, errors.New("sqlite: missing temporary directory anchor")
	}
	return open(path, vfs, openReadWrite|openCreate|openExtendedResultCode, true)
}

// OpenExistingVFS is [OpenVFS] of a database file that exists: it does not create the file, and
// fails with SQLITE_CANTOPEN if there is none.
func OpenExistingVFS(path, vfs string) (*Conn, error) {
	return open(path, vfs, openReadWrite|openExtendedResultCode, false)
}

func open(path, vfs string, flags int, temporary bool) (*Conn, error) {
	if strings.IndexByte(path, 0) >= 0 {
		return nil, errors.New("sqlite: path contains a NUL byte")
	}
	if strings.IndexByte(vfs, 0) >= 0 {
		return nil, errors.New("sqlite: VFS name contains a NUL byte")
	}
	return openDatabase(path, vfs, flags, temporary)
}

// Prepare one SQL statement. It refuses SQL without a statement, and SQL that continues with
// anything but spaces, tabs, line breaks and form feeds after the first statement, including
// comments and a NUL byte, because SQLite would ignore that part. Some PRAGMAs take effect when they
// are prepared, and so take effect even when the SQL after them is refused.
func (c *Conn) Prepare(sql string) (*Stmt, error) {
	s, tail, err := c.PrepareFirst(sql)
	if err != nil {
		return nil, err
	}

	// A statement that prepared always has its tail.
	rest := sql[tail:]
	if strings.Trim(rest, " \t\n\f\r") != "" {
		if s != nil {
			_ = s.Finalize()
		}
		if len(rest) > 100 {
			rest = rest[:100] + "..."
		}
		return nil, fmt.Errorf("sqlite: SQL continues after the first statement: %q", rest)
	}
	if s == nil {
		return nil, errors.New("sqlite: no statement in SQL")
	}
	return s, nil
}

// Exec one SQL statement to completion, discarding any rows it returns. The SQL is checked as by
// [Conn.Prepare].
func (c *Conn) Exec(sql string) error {
	s, err := c.Prepare(sql)
	if err != nil {
		return err
	}
	for {
		ok, err := s.Step()
		if err != nil {
			_ = s.Finalize()
			return err
		}
		if !ok {
			return s.Finalize()
		}
	}
}

// Type of a value.
type Type int

const (
	TypeInteger Type = 1
	TypeFloat   Type = 2
	TypeText    Type = 3
	TypeBlob    Type = 4
	TypeNull    Type = 5
)

func (t Type) String() string {
	switch t {
	case TypeInteger:
		return "integer"
	case TypeFloat:
		return "float"
	case TypeText:
		return "text"
	case TypeBlob:
		return "blob"
	case TypeNull:
		return "null"
	default:
		return fmt.Sprintf("Type(%d)", int(t))
	}
}

// prepared counts the statements that the connections of the process have prepared.
var prepared atomic.Int64

// Prepared is the number of statements that all connections of the process have prepared so far, each of a
// text that [Conn.Exec] ran among them, and none that SQLite prepared again itself.
func Prepared() int64 {
	return prepared.Load()
}

// Value of a row, as [Stmt.Row] reads it: its type, and the field for that type, of which none is set for
// NULL. The Blob of an empty blob is not nil.
type Value struct {
	Type    Type
	Integer int64
	Real    float64
	Text    string
	Blob    []byte
}

// MaxBatch is the most rows that a [Batch] holds.
const MaxBatch = 32

// Run is a statement that [Conn.RunAll] runs, as [Stmt.Run] does without arguments: First gets the values of its first row,
// and Rows the number of its rows. With Ends set, which takes a First with room for a value, it is the last that runs where
// the first value of its first row is the integer Until.
type Run struct {
	Stmt  *Stmt
	First []Value
	Rows  int
	Ends  bool
	Until int64
}

// last reports whether no statement runs after this one, which has run, by Ends.
func (r *Run) last() bool {
	return r.Ends && r.Rows > 0 && len(r.First) > 0 && r.First[0].Type == TypeInteger && r.First[0].Integer == r.Until
}

// CheckpointMode of [Conn.Checkpoint], with the number that SQLite gives it.
type CheckpointMode int

const (
	// CheckpointNoop copies nothing, does not take the lock of a checkpoint, and says how long the write-ahead
	// log is.
	CheckpointNoop CheckpointMode = -1
	// CheckpointPassive copies every frame that no reader may still need, and waits for nobody.
	CheckpointPassive CheckpointMode = 0
)

// Checkpoint is the answer of [Conn.Checkpoint]: whether the checkpoint could not start, because another
// connection checkpoints, the number of frames in the write-ahead log, and how many of them are in the file
// of the database. SQLite gives -1 for both numbers when the checkpoint could not start, and for a database
// without a write-ahead log.
type Checkpoint struct {
	Busy        bool
	Log, Copied int
}

// checkBind refuses a bind to the parameter at index i: on a finalized statement first, with
// SQLITE_MISUSE, and then for an index out of range, with SQLITE_RANGE. It returns nil otherwise.
func (s *Stmt) checkBind(i int) error {
	if s.isFinalized() {
		return errorFromCode(codeMisuse)
	}
	if i < 1 || i > math.MaxInt32 {
		return errorFromCode(codeRange)
	}
	return nil
}

// Bind args to the first parameters, each as its own type, by a call for each. It fails as [Stmt.BindInt64] does.
func (s *Stmt) Bind(args []Value) error {
	for i, v := range args {
		var err error
		switch v.Type {
		case TypeInteger:
			err = s.BindInt64(i+1, v.Integer)
		case TypeFloat:
			err = s.BindDouble(i+1, v.Real)
		case TypeText:
			err = s.BindText(i+1, v.Text)
		case TypeBlob:
			err = s.BindBlob(i+1, v.Blob)
		default:
			err = s.BindNull(i + 1)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// rest is [Stmt.Reset] and [Stmt.ClearBindings].
func (s *Stmt) rest() error {
	err := s.Reset()
	s.ClearBindings()
	return err
}

func (s *Stmt) mustNotBeFinalized() {
	if s.isFinalized() {
		panic("sqlite: statement is finalized")
	}
}

func (s *Stmt) mustHaveColumn(i int) {
	if n := s.ColumnCount(); i < 0 || i >= n {
		panic(fmt.Sprintf("sqlite: column index %v out of range for %v columns", i, n))
	}
}

func (s *Stmt) mustHaveRow(i int) {
	s.mustHaveColumn(i)
	if !s.row {
		panic("sqlite: no current row")
	}
}
