# A shared limit on SQLite temporary files and read spools

## Step 1. Check what happens when the writer reaches the limit

**Author:** sorter-limit

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sorter-limit/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Count the live sizes of SQLite temporary files together with the logical bytes of read spools under one statement limit. Check each file kind, rollback, replay, telemetry, concurrent readers, the browser, and the cost of counting. Stop for a decision if refusing a write threatens the transaction.

**Inferred intent:** A statement that needs too much temporary space should leave the instance serving and the transaction usable. A real disk failure must still stop the instance.

### What I did

I traced the temporary files through /internal/sqlite/c/sqlite3.c, the key tables in /internal/core/tx.go, and the savepoint in /internal/engine/tx.go.

### Why

An application statement can span several SQLite statements. A write transaction keeps its touched keys in SQLite's temporary database until commit.

### What worked

I ran `explain` through the pinned binding. An unindexed order and a create index used `SorterOpen`, `SorterInsert`, and `SorterSort`. A limited order, an insert with returning, and a row number window used `OpenEphemeral`. The latter two occur inside the writer. SQLite's page caches and 64 KiB journal spill threshold control when files open. They do not cap file size.

### What didn't work

`time go run ./.scratch-sorter-limit` initially failed opening the Go build cache with `operation not permitted`. I repeated it with cache access. My first probe made the second and later TEMP database writes fail, which lost the transaction. To check whether these writes actually grew the file I replaced that fault with a size check. In `s4ql_write` in /internal/sqlite/faultvfs/faultvfs.go, before calling the real write, I returned `SQLITE_TOOBIG` if the kind was `SQLITE_OPEN_TEMP_DB` and `offset+n > 1`. I used a fresh database through `sqlite.OpenVFS` and ran each statement separately.

```sql
pragma journal_mode=wal;
create table main.t(k blob primary key) strict, without rowid;
begin;
savepoint s4ql_statement;
insert into main.t values(x'01');
create table temp.touched(k blob primary key) strict, without rowid;
create table temp.existed(k blob primary key) strict, without rowid;
insert or ignore into temp.touched values(x'01') returning 1;
release s4ql_statement;
savepoint s4ql_statement;
insert into main.t values(zeroblob(4000000));
insert or ignore into temp.touched values(zeroblob(4000000)) returning 1;
rollback to s4ql_statement;
select count(*) from main.t;
```

With `time go run ./.scratch-sorter-limit 2>&1` the last insert attempted writes ending at 12,288 and 4,096 bytes. Both would grow the empty file. The call returned `sqlite: string or blob too big (code 18)` with autocommit already true. Rollback gave `sqlite: no such savepoint: s4ql_statement (code 1)`. The count was zero. Looking up the lost tracking table gave `panic: sqlite: no such table: temp.touched (code 1)` in the probe. I removed the probe and the temporary VFS edit.

### What I learned

In /internal/sqlite/c/sqlite3.c, `pager_playback_one_page` can write a page that previously existed only in memory. If `sqlite3VdbeCloseStatement` fails during the rollback of the internal insert, `sqlite3VdbeHalt` rolls back the entire transaction. The first statement and its key tables disappear while the core still holds its bookkeeping. The existing core refuses to continue after a cache failure. Translating this to a recoverable statement error would be unsafe.

### What was tricky

A non-special SQLite result code avoids the immediate whole-transaction rollback of some errors, but cannot protect the rollback itself. With a 4,096-byte cap the single large key allowed rollback. Inserting a small second key into both tables before the large key in that same savepoint made the explicit rollback need an 8,192-byte file and fail too.

### What warrants review

The temporary database holding transaction keys has a longer lifetime than a statement. Its pager may also flush at cache commit, after publication. A limit that can deny recovery or finalization needs a different design.

### Future work

Decide whether to exempt the writer's transaction state from the statement limit or reserve enough space before modifying that state to guarantee rollback. The brief asks for a decision here.

## Step 2. Bound disposable files

**Author:** sorter-limit

### Prompt Context

**Verbatim prompt:** Lead here. Read the answer at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sorter-limit/answer-1.md and carry on.

**Interpretation:** Exempt the writer's temporary database and recovery journals. Keep disposable sorts and transient B-trees subject to the statement limit on all connections.

**Inferred intent:** A refusal must preserve earlier statements even on the writer.

### What I did

Added the file wrapper in /internal/sqlite/tempfile.h and a budget shared by the Go binding and its files. The browser's VFS keeps a budget on each anonymous disposable file too.

### Why

The sorter and the TEMP rollback journal both use SQLITE_OPEN_TEMP_JOURNAL. In the pinned source only vdbeSorterOpenTempFile asks for output flags. Both paths from sqlite3JournalOpen pass a null pointer. OpenEphemeral uses TRANSIENT_DB with journaling omitted.

### What worked

The binding test passed at, above, and one byte below each measured peak. The same test rolls back changes to main and temp under a one-byte budget. `make check-browser` compiled the WebAssembly packages and tests.

### What didn't work

`go test -run '^TestTempBudget$' ./internal/sqlite` first gave `undefined: sqlite.NewTempBudget`. During editing, `gofmt` gave `internal/sqlite/sqlite.go:453:10: expected ';', found bool`. I moved the fields from the local statement declaration to the struct.

### What I learned

The sorter has a minimum run of 250 pages. Lowering cache_size alone cannot force a tiny sort to spill.

### What was tricky

A file keeps its budget while a query yields. The refusal has a private extended code and a connection marker. A genuine I/O failure still travels through SQLite.

### What warrants review

Recheck the output flags on a SQLite update. Check that the VFS releases its handle after a failed open and on close.

### Future work

Exercise the combined budget, the writer at every offset, and replay.

## Step 3. Share the statement budget and check rollback

**Author:** sorter-limit

### Prompt Context

**Verbatim prompt:** Lead here. The machine is fine again. Continue from where you paused, under the decision in answer-1.md, and write the report when you are done.

**Interpretation:** Finish the shared limit on read spools and disposable files on readers and the writer. Show that refusing any write to those files preserves earlier changes and their log.

**Inferred intent:** The caller can recover from a large statement by changing its query or its budget. Replay must always be able to apply a commit that a writer accepted.

### What I did

I passed the statement's SpoolUsage through the context of scans and writes in /internal/engine. In /internal/core/readspool.go the cache and each read spool reserve bytes on one TempBudget. The connection restores the previous budget on leaving a call, since one scan can yield to another. A sorter file keeps the budget it opened with. Commit, rollback and replay have no statement budget.

I kept the existing logical spool counters and added statement.sort_bytes to the statement event and span. It measures the peak of live SQLite sorter and transient files. A write refused before the first byte can have a peak of zero. I changed the error text to “statement spool size limit exceeded” since it now covers writes.

### Why

Two independent checks could let the sum pass the limit. The mutex around growth reservations also covers SQLite's own sorter threads. The default build uses zero worker threads. TestTempBudgetThreaded asks SQLite for two.

### What worked

TestSorterSharedBudget fits a sort and a spool separately under 3,000,000 bytes. It refuses their overlap, then delivers all 40 groups after an index removes the sort. TestSorterReaders keeps one query open while eight readers sort and checks both CREATE INDEX and a DELETE with a sorted subquery on the writer.

TestSorterLimit checks the live file handles, reuses the same reader, refuses CREATE INDEX and the window in KeysBy, checks the log, then replays a committed index into a fresh cache with a one-byte limit. TestSorterDiskFull stops the instance on a real SQLITE_FULL from the lower VFS.

In TestSorterRollbackOffsets I made the lower VFS return the private code once per attempt, advancing by one write each time. This gives SQLite the same failure and also tests that the binding requires its own refusal marker. All 267 writes of CREATE INDEX, 267 of the row_number window and 81 of INSERT RETURNING allowed rollback to the statement savepoint. Each attempt checked the earlier rows and the final commit checked the earlier insert, delete and annotation. The large value returned here forces SQLite's ephemeral table to spill. The real touch statement returns one integer. The engine holds application RETURNING rows in Go.

### What didn't work

`go test -run '^TestSorter' ./internal/core` first failed with `usage.Context undefined` and `usage.SortBytes undefined`. With `go test -short -run '^TestSorter' -v .` the DELETE test first got `s4ql: not supported: LIMIT under an ORDER BY that can tie; add the columns of a unique key of t to the ORDER BY, such as its primary key k (at offset 56)`. I added k.

The reviewer spotted that failed growth was counted in the peak. With `go test -count=1 -short -run '^(TestSorterDiskFull|TestSorterSharedBudget|TestSorterRollbackOffsets)$' ./internal/core .` the new assertion failed with `Expected "0", but got "4096"`. I split the reservation from the successful size change. The reviewer also asked for a count of the faults actually triggered at each offset, the error text change and corrections to comments. I made all four changes. The lead runs the other two review families.

`make lint` reported `conn_test.go:6276:29: SA1019: (go.opentelemetry.io/otel/attribute.Value).Emit is deprecated: Use [Value.String] instead. (staticcheck)`. The span assertion uses String now.

### What I learned

Returning the same SQLite code below the wrapper never matched the limit. Injecting a real disk failure also showed that the transaction ending unexpectedly has an independent safeguard.

### What was tricky

A write outside a statement savepoint still needs its whole transaction rolled back. Inside a savepoint the writer must stay usable until the engine rolls back just that statement. A scan changes nothing. In each case an unexpected return to autocommit takes the stop path.

### What warrants review

The peak and the final number of logical bytes need not occur at the same time. Their sum can exceed the limit even when the statement fits.

### Future work

The writer's TEMP database and recovery files remain unbounded beyond transaction size. Step 1 shows why a simple cap on them is unsafe.

## Step 4. Measure the files and check the tests

**Author:** sorter-limit

### Prompt Context

**Verbatim prompt:** Lead here. The machine is fine again. Continue from where you paused, under the decision in answer-1.md, and write the report when you are done.

**Interpretation:** Measure the cost of counting and the sizes that the default covers. Check that the tests catch each planted failure.

**Inferred intent:** Make the scope of the limit and the evidence for the rollback exemption available to the next person changing SQLite or the writer.

### What I did

I used a Go test overlay to measure 300,000 rows of a STRICT WITHOUT ROWID table with integer primary key k, integer g equal to (k*7919)%300000, and a 32-byte text v. Each timed sort ran `select k,+g,v from t order by +g,k` to completion on the same connection. I alternated the order of pairs, discarded one warm-up per mode and took ten timings each. The baseline left the connection's budget nil. I recorded Go TotalAlloc deltas, SQLite's allocation high water and the sizes of temporary files. I removed the overlays.

The package READMEs and /docs/todo/operators.md record the sharing rule, the output flags that distinguish the sorter from rollback, the new telemetry and the remaining transaction state question.

### Why

The page cache governs when a file opens. It gives no useful upper bound on the disk space that sorting a large result requires.

### What worked

`go test -v -count=1 -overlay=.scratch-sorter-limit/measure.json -run '^TestMeasureSorter$' ./internal/sqlite` took 3.339 s. The median was 62.461 ms without counting and 63.267 ms with it. Warm Go allocations were 96 and 144 bytes respectively. SQLite peaked at 4,265,368 bytes in either case.

| Operation | Peak bytes in counted files |
| --- | ---: |
| Unindexed order | 12,834,237 |
| Same order with LIMIT 299999 | 16,322,560 |
| CREATE INDEX on v | 11,667,132 |
| Number keys by g and k | 4,101,327 |
| INSERT SELECT RETURNING k and a 40-byte blob | 17,129,472 |
| INSERT SELECT RETURNING 1 | 3,772,416 |

Separate peaks of exempt files were 15,297,100 bytes for the savepoint journal, 4,445,144 for the TEMP rollback journal and 7,163,904 for TEMP itself. Updating all main rows within a savepoint used zero counted bytes.

The full Go test run passed with only the root and the two S3 packages under -short. The binding, fault VFS and core passed Clang's address sanitizer. Both simulations passed. The new tests passed 50 times under -race. After review the focused tests passed again under the sanitizer and race detector, as did the build, vet, lint and browser compilation. The last KeysBy extension passed the same focused checks.

### What didn't work

I ran `go test -count=1 -short -timeout=90s -overlay=.scratch-sorter-limit/NAME.json -run '^TEST$' PACKAGE` with these changes, one at a time.

- Treat a refusal as a disk error. TestSorterLimit got `the instance has stopped: local I/O failure: refusal`.
- Treat disk full as a refusal. Changing just the local error classifier left the independent guard on a lost transaction. Changing both made TestSorterDiskFull get `read spool size limit exceeded` where it wanted `local I/O failure`.
- Keep the charge on close. TestTempBudget reported `closed file still charged`.
- Ignore the logical spool reservation. TestSorterSharedBudget got `<nil>` for the query that should fail.
- Apply the limit during replay. TestSorterLimit got `the log is broken: sqlite: temporary file size limit exceeded`.

### What I learned

The largest counted peak was about 1.6 percent of 1 GiB for these narrow rows. A different row width or several live spools can change that substantially.

### What was tricky

Under load the medians moved by tens of milliseconds in either direction. The final paired measurement is one observation, with no speed guarantee.

### What warrants review

Recheck the output flags and rollback tests when replacing the SQLite amalgamation. The browser build compiled locally. Only CI has Chromium for the runtime tests.

### Future work

Bound transaction state only with a design that keeps rollback possible. The lead runs the remaining review families.

## Step 5. Check the journal exemptions and keep refusals with their connection

**Author:** sorter-limit

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sorter-limit-2/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Cover the journal exemptions in the core, fix how the browser reports a refusal across budget changes, and check the result codes of reset and finalize.

**Inferred intent:** A statement that runs out of space must preserve earlier writes. An unrelated SQLite error must reach the caller unchanged.

### What I did

In /internal/core/index_test.go I committed TEMP pages on the writer, then changed them and the main table inside a savepoint under a one-byte limit. A sort hit the limit. The writer rolled back to the savepoint and committed the writes on either side of it.

In /internal/sqlite/browser/vfs.js each file keeps its opening budget and reports a refusal on the connection. In both bindings, reset and finalize check the private result code as well as the statement marker. In /internal/sqlite/tempfile.h I used SQLite's own `sqlite3OsSectorSize`, which checks for a missing method. I corrected the comments on reservations and statement budgets.

### Why

A transient table can grow across several calls to step. The connection can have a different budget by then, or none. The shared test grows a DISTINCT table, reserves the opening budget's remaining bytes, and clears the connection budget before stepping again.

### What worked

The build, vet, lint, browser compilation, binding and core tests, and short root tests passed. The three new tests passed 50 times under the race detector. The binding, fault VFS, and core passed under Clang's address sanitizer. A C probe checked the sector size with a missing callback and an 8192-byte callback. A JavaScriptCore probe opened a file after a nested step on another connection, changed the budget, forced a refusal, and checked the marker and the refund on close.

### What didn't work

`go test -count=1 -overlay=.scratch-sorter-limit/journal.json -run '^TestSorterJournals$' ./internal/core` first failed opening the Go build cache with `operation not permitted`. With cache access the overlay that dropped `&& out` failed the TEMP update with `sqlite: temporary file size limit exceeded`. Repeating with `-overlay=.scratch-sorter-limit/subjournal.json` to charge savepoint journals failed the main update with the same error. I removed both overlays.

Before the fix, `go test -count=1 -run '^Test(Stmt_RefusalCode|TempBudgetChange|SorterJournals)$' ./internal/sqlite ./internal/core` reported `sqlite: temporary file size limit exceeded` for the integer overflow with a stale marker. The first core fixture also yielded a row at `index.go:979`. Twelve 33,000-byte blobs fit in the sorter's minimum buffer. I increased the main update to 200,000 bytes per row. Running `.scratch-sorter-limit/probe .scratch-sorter-limit/before.js .scratch-sorter-limit/probe.js` against the original JavaScript with its three-argument step wrapper gave `Error: wrong refusal marker`.

### What I learned

Committing the TEMP pages before the savepoint makes the test sensitive to charging either journal independently.

### What was tricky

A small page cache forces journal writes but does not guarantee a sorter spill. The test needs both.

### What warrants review

Chromium is unavailable locally. CI runs the shared tests against the browser binding. The JavaScriptCore probe exercised only the VFS.

### Future work

Before enabling SQLite sorter threads, move the refusal marker to the statement. I recorded this in /docs/todo/operators.md and the upgrade checklist in /internal/sqlite/README.md.
