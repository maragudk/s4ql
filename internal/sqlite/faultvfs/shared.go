package faultvfs

// Op is a set of file operations, as bits.
type Op int

const (
	// Open a file, which fails with SQLITE_CANTOPEN.
	Open Op = 1
	// Read from a file, which fails with SQLITE_IOERR_READ.
	Read Op = 2
	// Write to a file, which fails with SQLITE_IOERR_WRITE.
	Write Op = 4
	// Truncate a file, which fails with SQLITE_IOERR_TRUNCATE.
	Truncate Op = 8
	// Sync a file, which fails with SQLITE_IOERR_FSYNC.
	Sync Op = 16
	// Size of a file, which fails with SQLITE_IOERR_FSTAT.
	Size Op = 32
	// Lock a file, or raise its lock, which fails with SQLITE_IOERR_LOCK. Unlocking never fails.
	Lock Op = 64
	// AnyOp of the operations above.
	AnyOp = Open | Read | Write | Truncate | Sync | Size | Lock
)

// File is a set of kinds of file, as SQLite's SQLITE_OPEN_ flags name them.
type File int

const (
	// MainDB is the database file.
	MainDB File = 0x00000100
	// WAL is the write-ahead log.
	WAL File = 0x00080000
	// MainJournal is the rollback journal.
	MainJournal File = 0x00000800
	// Temp is every temporary file: of a temporary database, its journal, a statement journal, and a
	// transient database.
	Temp File = 0x00000200 | 0x00001000 | 0x00002000 | 0x00000400
	// AnyFile of the kinds above, and a super-journal.
	AnyFile File = MainDB | WAL | MainJournal | Temp | 0x00004000
)

// Fault that a [VFS] makes: the operations in Ops on files of the kinds in Files fail.
type Fault struct {
	Ops   Op
	Files File
	// After is the number of matching operations that succeed before the first failure.
	After int
	// Times is the number of matching operations that then fail. Zero means every one.
	Times int
	// Code is SQLite's result code of a failure. Zero means the usual code of the operation.
	Code int
}
