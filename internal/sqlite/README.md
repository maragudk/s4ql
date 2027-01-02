# SQLite binding

`internal/sqlite` is the project's own small cgo binding to the official SQLite C code. The cache and the oracle use it.

The binding covers only what slice 1 of [docs/roadmap.md](../../docs/roadmap.md), the cache of the storage core in `internal/core`, and the tests of that cache need:

- open and close a database, in a file or `:memory:`, through the default VFS or one by its name
- find, register, and unregister a VFS, which the tests of the cache need for `faultvfs/`, and the tests of `strftime` for `clockvfs/`
- prepare one statement, and, for the oracle of the parser, prepare the first statement of any text and say where it ends
- deny the PRAGMAs that change settings for the whole process, which the oracle needs because it prepares any SQL
- keep the write-ahead log at the close of the last connection, without the checkpoint that SQLite runs there (`NoCheckpointOnClose`), which the storage core needs once it has stopped for a local I/O failure
- plan the statements of a connection by their text alone (`KeepPlans`, `SQLITE_DBCONFIG_ENABLE_QPSG`), so that no value of a parameter makes SQLite prepare a statement again, and say how often SQLite did that (`Stmt.Reprepared`), which the storage core needs for the statements that it keeps
- checkpoint the write-ahead log without a statement (`Checkpoint`, `sqlite3_wal_checkpoint_v2`), in the modes `noop` and `passive`, with the row of `pragma wal_checkpoint` as its answer, which the storage core needs after each commit
- lower the length limit of a connection, which the shape check of the SQL parser in `internal/sql/shapetest` needs because it evaluates any expression
- add stubs of the functions `regexp` and `match`, and of `glob` with ESCAPE, to a connection with `AddTestFunctions`, which the shape check in `internal/sql/shapetest` needs because SQLite has no function of its own that runs for REGEXP, MATCH, and GLOB ... ESCAPE. The stubs give the operators a meaning that SQLite does not give them, so they are for the connections of tests only
- put a `randomblob` whose bytes are a pure function of their number in place of SQLite's own on a connection, with `AddTestRandomblob`, which the oracles of the tests of `randomblob` need to compare a statement with it exactly. It is for the connections of tests only
- bind and read 64-bit integers, reals, text, and blobs, which slice 4 needs, and bind NULL
- read the column count, the column names, and the type of each value
- step, reset, and finalize, and step with a context that stops the step when it ends (`StepContext`), through a progress handler that calls Go every 10,000 instructions of the virtual machine, which the storage core needs to stop a sort of a scan whose context has ended; the handler stops a step only while its statement runs, so a step that has failed keeps its error, and a test can set the period with `SetProgressPeriod`
- report whether a connection is in a transaction (`Autocommit`, `sqlite3_get_autocommit`), which the storage core needs to tell a stop for a context from a transaction that SQLite rolled back
- run a statement with `Exec`
- return errors with SQLite's extended result code, its message, and the byte offset of the error in the SQL text (`sqlite3_error_offset`)

It also reports the SQLite version, the source ID, the compile options, the keywords, and with `MemoryUsed` the memory that SQLite allocates and its high-water mark (`sqlite3_status64`), so that a test can bound what SQLite holds as well as what Go does. `Tokenize` splits SQL text with SQLite's private tokenizer `sqlite3GetToken`, which no public API exposes, so that the Go tokenizer in `internal/sql/token` can be checked against it. It is a wrapper in the binding's translation unit and not a second compile of SQLite: production builds then carry no second copy, and the build cache tracks the vendored source through `source.h` as it does for the rest of the binding. The stubs of `AddTestFunctions` and the function of `AddTestRandomblob`, from `fixedrandom.h`, are static C in the same translation unit, so the rules under "Symbols" below hold. More is added when a slice needs it.

The vendored version is SQLite 3.55.0, from https://sqlite.org/2026/sqlite-amalgamation-3550000.zip.

## Why our own binding

The oracle is then the real C code and not a translation of it, the project chooses the SQLite version and the compile options and updates on its own terms, and no third-party code sits between the engine and SQLite. `modernc.org/sqlite` was considered first and dropped for these reasons.

The API fits the engine, not `database/sql`, and stays small. It can change shape when the engine needs it to, for example to return several rows per call into C.

## Compile options

`options.h` holds the compile options, each with its reason, and the options that were considered and left out. Every option is a way in which this build differs from a stock build of SQLite, so an option is added only for a reason that `options.h` states, never for performance alone. The research behind the choice, which covers every option on https://sqlite.org/compile.html, is in [docs/research/sqlite-compile-options.md](../../docs/research/sqlite-compile-options.md).

`SQLITE_MAX_MMAP_SIZE=0` covers the database file only. In WAL mode SQLite memory-maps the wal-index (`-shm`) file in any case, so an I/O error there can still arrive as a signal. This is an open point in [docs/todo/wal-index.md](../../docs/todo/wal-index.md).

## Requirements

- cgo and a C compiler (clang or gcc)
- Docker, for `make test-asan` on macOS

## Layout

- `c/` holds the vendored amalgamation, unmodified: `sqlite3.c`, `sqlite3.h`, `sqlite3ext.h`, and `shell.c`. It also holds `c/source.json`, which records the download URL, size, SHA3-256 (as published on sqlite.org), and SHA-256 of the zip, and the SHA-256 of each vendored file.
- `options.h` holds the compile options, described below. Both the binding and the C programs that the tests build use it.
- `source.h` is generated by the update tool and holds the version and the SHA-256 of each vendored file. The go command rebuilds a package only when a file in its own directory changes, not one in `c/`, so this header is what makes an update of `c/` rebuild the binding.
- `sqlite.go` is the binding. All C calls are in this one file. `progress.go` holds the Go function that the progress handler calls. `asan.go` and `noasan.go` tell it whether it is built with `-asan`. `shared.go` holds the part of the API that the cgo build and the browser build (`sqlite_browser.go`, described in [browser/README.md](browser/README.md)) have in identical form: the types `ResultCode`, `Error`, and `Type`, the opens, `Prepare`, `Exec`, and the checks that the binds and the reads of columns make. Both builds compile it, and it calls SQLite only through the functions that each build defines.
- `tempvfs.h` wraps the selected VFS for each named database and each connection that `OpenTempVFS` opens through cgo. It records [failures of the disk that SQLite does not report](#failures-of-the-disk-that-sqlite-does-not-report). `OpenTempVFS(path, vfs)` opens an anonymous temporary database for a [read spool](../core/README.md#a-read-spool). It resolves `path` through the selected VFS to locate the spill directory. The file at `path` need not exist. SQLite opens a file only when the pager writes pages to disk.
- A statement that runs for its first row, or for none, takes one crossing into C: `Stmt.Run` binds its arguments, steps it to its end, gives the columns of its first row and the number of the rows, and puts it at rest. `Stmt.Start` binds and steps to the first row of a statement whose other rows `Stmt.StepRow` gives, and `Conn.RunAll` runs several statements in a row, up to the first that fails. The arguments, and the texts and blobs of a row, go through memory of the connection (`scratch`), and larger ones by the separate calls. In the browser build each of these is made of the separate calls, and `TestStmt_Run` and `TestConn_RunAll` compare the two.
- Several rows of a statement take one crossing too. `Stmt.StartRows` binds, steps, and reads the first rows into a `Batch`, and `Stmt.StepRows` reads the next ones, also after a `Stmt.Start`. `Batch.Next` gives them one by one. `Batch.Left` says how many it has read and not given. A call reads as many rows as its caller asks for, at most 32 (`MaxBatch`), and fewer where a row has more than eight columns, since a batch holds 256 values. It puts the statement at rest after the last row. The texts and blobs of a batch share 4 KiB. At a row that no longer fits the call ends, the statement stands at that row (`Batch.stands`), and the next call begins with it; a row that is too long for an empty batch comes alone. The rows before an error are in the batch, and the caller decides what to do with them. The context stops the first step alone. A batch belongs to one run of a statement at a time, and `Batch.Clear` makes it ready for another: it drops the rows, and forgets that the statement stood at one. In the browser build a batch holds one row.
- The wrapper gives each unnamed temporary file a random name beside the named database or the path passed to `OpenTempVFS`, so connections can spill to different directories in one process. On Unix, the VFS unlinks the file before SQLite writes to it. `Conn.RemoveTempFiles` removes only empty regular files whose names match this database's temporary files. It needs no directory lock. If cleanup unlinks a new file first, the Unix VFS ignores the failed unlink, the wrapper checks that the name is gone, and SQLite keeps using the open descriptor. On Windows, the VFS sets `FILE_FLAG_DELETE_ON_CLOSE`. CI neither builds nor runs the Windows code. In the browser, the VFS keeps temporary files anonymous and in memory.
- `update/` is the tool that vendors and verifies the amalgamation.
- `faultvfs/` is a VFS for tests, which wraps the default VFS and makes file operations fail on demand. Its C code uses only the types of `sqlite3.h` and the function pointers of the default VFS and its files, and calls no function of SQLite by its symbol, so it holds no second copy of SQLite, and the rules under "Symbols" below hold. It registers itself through `RegisterVFS`. A rule of `depguard` in `.golangci.yml` lets only test files import it. Its types `Op`, `File`, and `Fault` are in `faultvfs/shared.go`, which the cgo build and the browser build both use.
- `clockvfs/` is a VFS for tests whose clock a test sets. It wraps the default VFS and passes every method on to it but `xCurrentTimeInt64` and `xCurrentTime`, so a connection opened through it sees `'now'` as the time that `VFS.Set` set, to the millisecond. The tests of `strftime` use it as an oracle whose clock is that of s4ql's side. Its C code reaches SQLite only through function pointers, as that of `faultvfs/` does, and it registers itself through `RegisterVFS`.
- `fixedrandom.h` holds the C code of the `randomblob` of `AddTestRandomblob`: SQLite's `randomBlob` with bytes that are a pure function of the length of the blob in place of random ones. The length is the argument as an integer, and 1 below 1, and a length above the length limit fails with `string or blob too big` before anything is allocated, as in SQLite. Like SQLite's own, the function is not deterministic, so SQLite computes it at each call. `TestConn_AddTestRandomblob` holds it to SQLite's own `randomblob` for the type, the length, and the errors. Every function of the header is static, and `sqlite.go` includes it after the amalgamation; `crosscheck/mattnrandom` includes it too. The header is in the directory of the binding, away from the Go code in `fixedrandom/`, because the go command rebuilds a package only when a file in its own directory changes: a change of the header rebuilds the binding. `crosscheck/mattnrandom`, in another directory, does not see a change of it until its build cache is cleaned, and its test then fails against `Fill`.
- `fixedrandom/` is a package for tests that gives the same bytes in Go: `Fill` gives the bytes of a blob of a length. With it on s4ql's side and `AddTestRandomblob` on SQLite's, both give the same blob for every call of `randomblob`. A rule of `depguard` in `.golangci.yml` lets only test files import it.
- `crosscheck/` is a separate Go module with the tests against `github.com/mattn/go-sqlite3`, and in `crosscheck/drivercheck` the differential test of the `database/sql` driver against it. `crosscheck/mattnrandom` gives mattn's copy of SQLite the `randomblob` of `fixedrandom.h`, through an automatic extension (`sqlite3_auto_extension`), since mattn's connect hook gives no handle of its connection.

## Temporary files of a statement

`Conn.SetTempBudget` sets the budget for files the connection opens from then on. A nil budget leaves them unlimited. Each file keeps its original budget until close, even when a scan yields to another statement on the connection. In the cgo build, a mutex in `tempbudget_native.go` protects the count shared by connections and sorter threads. The [core](../core/README.md#temporary-space-per-statement) reserves logical read spool bytes against the same budget.

The VFS counts only files SQLite can discard on a statement error. Transient tables and indexes use `SQLITE_OPEN_TRANSIENT_DB`. Sorter files and the TEMP database's rollback journal both use `SQLITE_OPEN_TEMP_JOURNAL`. Of the callers that open these files in the pinned SQLite, only `vdbeSorterOpenTempFile` asks `xOpen` for output flags. Both `sqlite3JournalOpen` and `memjrnlCreateFile` pass a null pointer. The TEMP database, its rollback journal, and the savepoint subjournal stay outside the limit so SQLite can [roll back a statement](../../docs/diary/2026-12-21-sorter-limit.md#step-1-check-what-happens-when-the-writer-reaches-the-limit).

`tempfile.h` reserves only the growth before a write or truncate. Shrinking or closing a file releases bytes. `TempBudget.Peak` records the most bytes the files held at once. The browser VFS in `browser/vfs.js` applies the same checks to anonymous files in memory. It installs the budget around each SQLite step and restores the previous one when the step returns.

The binding returns `ErrTempLimit` only when the VFS marks a refusal and SQLite returns the private extended code `S4QL_TEMP_LIMIT`. The code extends `SQLITE_TOOBIG` because `SQLITE_FULL` and `SQLITE_IOERR` can roll back the whole transaction, also at a read. `SQLITE_TOOBIG` does so only at a write without a statement journal, so a write that can sort must have one, as `create index` and an insert from a `select` do. A real disk failure still reaches the core as a local I/O error.

## Failures of the disk that SQLite does not report

SQLite drops the error of some reads. A rollback in the journal mode wal reads again the pages that the transaction changed, and `sqlite3RollbackAll` ignores a read that fails. `alter table ... add column` of a column with a CHECK constraint runs `pragma quick_check`, and a page that the check cannot read becomes a row of its report that the statement does not look at. The core has to stop for each such failure, so the binding does not rely on SQLite's result alone.

The wrapper of `tempvfs.h` wraps every file of a connection to a named database, not only the temporary ones. `s4ql_file_note` in `tempfile.h` records the first read, write, truncate, sync, look at the size, or map of the wal-index that fails with `SQLITE_IOERR` or `SQLITE_FULL`. A short read is no failure, and neither is a lock that another connection holds. The next result of `Stmt.Step`, `Stmt.Run`, or `Conn.Checkpoint`, or failed prepare, takes the record: if SQLite's own result is not such a failure, the call fails with the recorded code and "which SQLite did not report". The record belongs to the connection, so a failure on another connection to the same file does not fail its statements. `browser/vfs.js` does the same.

Not covered: a failure while a connection closes, a lock or an unlock that fails, and what SQLite's VFS for Unix itself ignores, such as a failed sync of the directory of a new file.

## Symbols

`sqlite.go` includes the amalgamation into its cgo preamble with `SQLITE_API` defined as `static`, so all of SQLite's symbols are local to that translation unit. Another copy of SQLite, such as mattn's, can therefore be linked into the same test binary. Without the `static`, the link fails with 271 duplicate symbols.

`TestSymbols` checks that no SQLite symbol is global, and the cross-check module links only if this holds.

Two rules follow:

- Every call of a function of SQLite by its symbol must stay in the translation unit of `sqlite.go`, which includes `tempvfs.h`. Other C code calls SQLite only through the function pointers that SQLite hands out, as `faultvfs/` does.
- `sqlite.go` must not use `//export`, which would copy the preamble into a second translation unit. The progress handler and the temporary file wrapper call Go functions exported from `progress.go` and `tempbudget_native.go`. Both preambles contain only declarations.

## Tests

`make test` runs the tests of the main module and of the cross-check module. They compare the binding with two references that run the same C code, so that any difference is a bug in the glue and not in SQLite.

The first reference is the official `sqlite3` shell. The tests build it from `c/shell.c` and `c/sqlite3.c` with `options.h` and the C compiler from `go env CC`. They check that the shell reports the same version, the same source ID, and exactly the same compile options as the binding, and that it gives the same results and error messages for slice-1 statements.

The tests also build `testdata/subtype.c` against the same compiled SQLite, to show the effect of `SQLITE_STRICT_SUBTYPE`, which only C code can see.

The second reference is `github.com/mattn/go-sqlite3`, for what the shell cannot exercise: parameter binding and typed column access. The cross-check module checks that:

- mattn's bundled C code is identical to `c/sqlite3.c`, apart from mattn's `#ifndef USE_LIBSQLITE3` wrapper
- the versions and the source IDs match
- both bindings read back the same integers, reals, texts, and blobs bound to parameters, also in differential fuzz tests: among them -0.0, the infinities, and NaN, texts with NUL bytes and invalid UTF-8, and blobs with zero bytes and the empty blob
- both bindings read the same reals and blobs from SQL and from a strict table
- both bindings give the same rows and errors for slice-1 scripts, also in a differential fuzz test

A nil slice is left out of the comparison of blobs: mattn binds it as NULL, and the binding as the empty blob.

mattn builds the same C code with other compile options. The differences that SQL can see are listed in `TestCompileOptions` in `crosscheck/`, and the comparisons avoid them: mattn does not enforce foreign keys on a new connection, accepts double-quoted strings, lacks the math functions unless it is built with the `sqlite_math_functions` tag, and lets `PRAGMA mmap_size` switch on memory-mapped I/O.

## Memory safety

The binding is memory-unsafe code, which Go's race detector and memory safety do not cover. `make test-asan` runs the tests, and then each fuzz test, of every package whose test binary links C under the C address sanitizer with `go test -asan`, and the other fuzz tests without it. A test binary links C if it links a package outside the standard library with cgo files, such as this one; the `Makefile` finds these with `go list`, so a new package falls on the right side by itself. The sanitizer finds faults in C code only, and `make test` and CI's jobs `test`, `test-core`, and `test-engine` run the other packages. Each fuzz test runs for `FUZZTIME`, which defaults to 30s. Go supports `-asan` only on Linux, so on macOS the target runs itself in a `golang` Docker container.

SQLite's lookaside allocator reuses memory inside its own slabs, where the sanitizer cannot see it, so a statement used after it is finalized would go unnoticed. A binary built with `-asan` therefore turns lookaside off on every connection it opens. Other builds keep it on.

`make fuzz` runs the fuzz tests without the sanitizer. On Linux, `FUZZFLAGS=-asan` adds it. Go's fuzzer measures coverage of Go code only, so for the C code the fuzzing is close to random mutation of the seeds.

CI runs the same work in jobs that run at the same time: `asan` runs `make asan-test` for every package but `internal/core`, `internal/engine`, and the driver check. `asan-core`, `asan-engine`, and `asan-drivercheck` run these three in shards that take about as long as each other (`make test-shard`, see `internal/testshard/shardtest`); the three jobs `asan-fuzz` each run a shard of the fuzz tests that link C with `make fuzz FUZZGROUP=c FUZZFLAGS=-asan FUZZSHARD=i/3 FUZZTIME=30s`, after `make fuzz-shards`, which checks that the shards hold every fuzz test once; and `fuzz` runs the others with `make fuzz FUZZGROUP=go FUZZTIME=30s`. The workflow `Nightly` runs each fuzz test for 5 minutes, and the planted bugs on 1,000 seeds.

## Updating SQLite

Run these steps from the repository root:

1. Run `make sqlite-update VERSION=x.y.z`. It reads the URL and the SHA3-256 from the PRODUCT lines on https://sqlite.org/download.html, downloads the zip, checks its size and SHA3-256, writes the files into `c/`, and rewrites `c/source.json` and `source.h`.
2. Bump `github.com/mattn/go-sqlite3` in `crosscheck/go.mod` to a release that bundles the same SQLite version. The cross-check tests fail until the versions and the C source match.
3. Check that the [sorter and rollback journal](#temporary-files-of-a-statement) still differ in how they request output flags from `xOpen`. The cgo and browser builds both rely on this distinction.
4. Check that `SQLITE_DEFAULT_WORKER_THREADS` is zero and that only tests set `pragma threads`. Any failing step clears the connection's refusal marker. Move the marker to the statement before enabling sorter threads.
5. Run `make test`, `make test-asan`, and `make lint`.

SQLite upgrades wait for mattn: the cross-check fails unless mattn bundles exactly the vendored version, so the project moves to a new SQLite only once a mattn release bundles it. This is deliberate, because the check guards against drift between the two references. The pin is kept at the newest release; [docs/todo/sqlite-pin.md](../../docs/todo/sqlite-pin.md#the-next-move) has the checklist of a move beyond the steps above, and what the last one changed. The one exception is an urgent SQLite fix that arrives before mattn has it: for that upgrade only, the version and source checks against mattn are skipped on purpose, and restored when mattn catches up.

For a version that is no longer on the download page, replace step 1 with:

```sh
go run ./internal/sqlite/update -version x.y.z -url URL -sha3 HASH
```

`make sqlite-verify` checks that the URL in `c/source.json` is the amalgamation of the recorded version on sqlite.org, and, while the version is on the download page, that the recorded size and SHA3-256 match it. It then downloads the zip again, checks it against `c/source.json`, compares every vendored file with it byte for byte, and checks `source.h`. CI runs it only on changes to `c/`, `source.h`, or `update/`, so that CI does not fail whenever sqlite.org is down.
