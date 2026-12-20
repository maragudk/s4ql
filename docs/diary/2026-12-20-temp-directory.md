# SQLite temporary files beside the cache

## Step 1. Reproduce a sort without a system temporary directory

**Author:** temp-directory

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-temp-directory/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Make every cache connection spill beside the cache, isolate instances, handle interrupted opens, and keep local failures fatal. Check the browser, measure a large sort, and plant the three faults from the brief.

**Inferred intent:** A writable cache directory should suffice on a host with a read-only root.

### What I did

I traced the opens of the writer and readers, the sorter's files, statement journals, and WAL checkpoints through the binding and /internal/sqlite/c/sqlite3.c.

### Why

A fault VFS can deny the unnamed opens that would consult the system temporary directory, independently for each instance.

### What worked

The core routes all cache connections through /internal/core/cache.go. The syntax oracle only prepares statements in memory.

### What didn't work

The checkpoint in the pinned SQLite has no temporary file to observe. It reads WAL frames into a buffer and writes them to the database.

### What I learned

The Unix VFS keeps a pointer to a supplied name until close. A generated name therefore needs storage that outlives the open call.

### What was tricky

Multiple processes may open the same cache, including during another instance's sort.

### What warrants review

Check the lifetime of the VFS and its names, the scope of cleanup, and the behaviour of the fault VFS below the wrapper.

### Future work

The read spool and its size limit are separate work.

## Step 2. Route each connection's temporary files through its own VFS

**Author:** temp-directory

### Prompt Context

**Verbatim prompt:** “Put the temporary files in the cache's directory”, from the same brief as step 1.

**Interpretation:** Give every unnamed open on a file-backed connection a private path in that database's directory. Keep the chosen VFS and its file operations.

**Inferred intent:** Multiple caches can spill independently without sharing any setting for temporary storage.

### What I did

The binding registers a named VFS in /internal/sqlite/tempvfs.h over the connection's chosen VFS. It passes through named opens, and uses the resolved main path and 128 random bits for unnamed opens. The allocated file holds the generated name until close. On Unix, /internal/sqlite/temp_unix.go looks for empty regular files with exactly the reserved name when /internal/core/core.go opens the cache. An opening spill holds a shared directory lock until the name is gone. Cleanup takes an exclusive lock without waiting and leaves a busy directory for a later open. Windows uses the delete-on-close flag, and the browser has no directory entry for an anonymous file.

### Why

An instance may have a spare on the same cache. A spill must never choose the system directory, overwrite a neighbour's file, or expose a named file containing rows.

### What worked

With the original binding, `go test -count=1 -run '^TestDB_tempDirectory$' ./internal/core/` failed on the sort with `the instance has stopped: local I/O failure: scan: the transaction of the cache has ended, after the error of a step: sqlite: disk I/O error (code 6410)`. The same test passed with the wrapper. Passing NULL to the underlying open again, then bypassing the wrapper for opens without CREATE, each brought back code 6410. Removing the size check from cleanup made `go test -count=1 -run '^TestOpen_tempFiles$' ./internal/core/` fail with `Expected "8", but got "7" (type int)`. I removed each fault after its run.

A temporary benchmark in the binding selected every column ordered by an unindexed integer from 300,000 rows with a 48-byte payload. With `go test -run '^$' -bench '^BenchmarkTempSort$' -benchtime=3x -count=5 ./internal/sqlite/`, the median was 71.58 ms before and 72.58 ms with the first working wrapper. The ranges overlapped. I removed the benchmark afterwards.

After review I compiled the original binding through a Go overlay and the final one normally. I alternated the binaries, reversing the order every pair, eight samples of five sorts each. While the tests ran the medians were 123.56 ms and 122.11 ms. Once my tests ended the medians were 100.35 ms and 103.95 ms, with overlapping ranges of 84.84–112.28 ms and 89.16–110.82 ms. The runs do not establish a consistent slowdown.

The full suite, cross-checks, and simulations passed, with 1,000 seeds per core workload and 100 seeds for the engine. The full suite and simulations started before the review fixes. After the fixes I ran all changed packages again, the public driver and bucket packages in short mode, the simulator tests, the browser build, lint, build, vet, and 50 race-enabled repetitions of the new tests. The three changed packages also passed with Clang's AddressSanitizer through `CGO_CFLAGS='-O1 -g -fsanitize=address -fno-omit-frame-pointer' CGO_LDFLAGS='-fsanitize=address' go test -short -count=1 -timeout 30m ./internal/sqlite ./internal/sqlite/faultvfs ./internal/core`.

### What didn't work

The first benchmark command hit `operation not permitted` opening the Go build cache, so I ran checks outside the sandbox. The cleanup test first got `Expected "file does not exist" (type *errors.errorString), but got "<nil>"`. The first `make lint` reported ``Error return value of `dir.Close` is not checked (errcheck)``. The directory now closes in a deferred function. I also bounded the number of names read at once.

`make test-asan ASANPKGS="maragu.dev/s4ql/internal/sqlite maragu.dev/s4ql/internal/sqlite/faultvfs maragu.dev/s4ql/internal/core" FUZZDIRS="internal/sqlite internal/core"` gave `/bin/sh: docker: command not found`. The native `go test -asan -short ./internal/sqlite ./internal/sqlite/faultvfs ./internal/core` gave `-asan is not supported on darwin/arm64`.

The first Clang run overlapped the new regression tests and showed the ATTACH and filename failures below, with no sanitizer finding. A later `make lint` reported `parallel golangci-lint is running` and passed on retry. An extra `make test-browser BROWSERPKGS=./internal/core BROWSERFLAGS='-count=1 -v -run TestScanIndex_order/should_sort_more_rows_than_SQLite_holds_in_memory'` reported `browser: no Chromium found; set S4QL_CHROMIUM to its path`.

### What I learned

The Codex reviewer spotted that ATTACH looks the VFS up again, that SQLite places file allocations back to back in super-journal recovery, and that Windows cannot use Unix locks. I kept the VFS registered until successful close, rounded the allocation up to eight bytes, and separated the Unix cleanup. I added a temporary-table spill, a lock held by another opener, and a long filename to the checks.

### What was tricky

`go test -count=1 -run '^(TestOpenVFS|TestDB_tempDirectory)$' ./internal/sqlite ./internal/core` confirmed both `sqlite: no such vfs: s4ql-temp-105592270 (code 1)` on ATTACH and `sqlite: unable to open database file (code 14)` for a 220-byte cache name. For names that would exceed 255 bytes with the suffix, the stem is now a digest. A rerun during the move of the tests into /internal/core/cache_unix_test.go saw `undefined: _xtest.TestDB_tempDirectory` and `undefined: _xtest.TestOpen_tempFiles`. I reran after the move.

### What warrants review

The name storage must stay valid through close, including a failed close with a statement still open. A checkpoint copies frames into the main database and needs no temporary file. /internal/core/cache_unix_test.go checks that it actually moved the frames and rejects opens outside the cache directory.

### Future work

Run the repository's Linux sanitizer target in CI. The browser's in-memory VFS needs no sweep.

## Step 3. Let a sweep unlink a spill during its open

**Author:** temp-directory

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-temp-directory-2/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Apply the review fixes for directory locks, optional methods, pathname limits, and cleanup, and test the window between creation and unlink.

**Inferred intent:** A filesystem that cannot lock directories should still support spills. An opener should find out if it has the wrong cache before it changes the cache's temporary files.

### What I did

I removed the directory locks and the allocation for the directory name from /internal/sqlite/tempvfs.h and the sweep in /internal/sqlite/temp_unix.go. The wrapper now leaves absent VFS methods unset and checks the resolved main path for room for the temporary suffix. /internal/core/core.go runs the sweep after setup. I moved the checks of the names and the sweep into the binding. The core tests now get an actual leftover from the test VFS.

### Why

An empty file can lose its name while SQLite opens it. The descriptor stays open. Requiring a directory lock can instead stop an instance on its first spill on a filesystem that refuses that lock.

### What worked

The Unix VFS lets a test replace the unlink system call. /internal/sqlite/faultvfs/temp_unix.go unlinks the new file and then tries again for SQLite. The second call gets `ENOENT`, which `unixOpen` ignores. The wrapper confirms that the name is gone, returns `SQLITE_OK`, and the test reads all 131,072 bytes back. Forcing the name to stay instead gives `SQLITE_IOERR_DELETE` (2570) and leaves an empty file for the next open.

### What didn't work

`go test -count=1 -run '^(TestTempVFS|TestConn_RemoveTempFiles|TestOpen_tempFiles)$' ./internal/sqlite ./internal/core` first hit `operation not permitted` opening the Go build cache. I ran it outside the sandbox. The core test first failed to compile with `in call to is.NotNil, type error of err does not match *T (cannot infer T)`. With that fixed and before the production edits, the optional method check reported `Not true`, the pathname check reported `expected *sqlite.Error, got <nil>: <nil>`, and the rejected cache's leftover was already gone (`no such file or directory`). Before the sweep fix, `go test -count=1 -run '^TestRemoveTempFile$' ./internal/sqlite` failed with `remove /var/folders/yz/4604vgr54fb4jnqf880y1jrr0000gp/T/TestRemoveTempFile12573820/001/spill: no such file or directory` when a second sweep removed the file after the first one's stat.

### What I learned

The pager in /internal/sqlite/c/sqlite3.c leaves eight bytes for `-journal`. Reducing the wrapper's `mxPathname` would also reduce the output buffer it passes to the lower VFS, which expects at least its own `mxPathname+1` bytes. I kept that buffer and checked the resolved path in `xFullPathname`. The test fills the Unix limit of 512 bytes exactly, then adds a byte to the database name and gets `SQLITE_CANTOPEN` (14).

### What was tricky

The Unix system call table is shared. The tests run the override only around one statement with no other SQLite activity, and restore the previous function on return. A separate test interposes on the Go removal after the stat, so the two sweeps need no timing assumptions.

### What warrants review

I checked the forwarded methods against SQLite's calls, the two trailing zeros in the file allocation at the pathname limit, and the cleanup order on rejection. I changed the boundary test to use the real Unix limit so the test VFS itself also honors the buffer contract.

The focused tests passed 50 times under the race detector. `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`, and `go test -count=1 -timeout 30m ./internal/sqlite/... ./internal/core/` passed. The same three packages as in step 2 passed under Clang's AddressSanitizer with the flags from that step.

### Future work

CI does not build or run the Windows branch. I left its delete-on-close code alone and recorded the gap in /internal/sqlite/README.md.
