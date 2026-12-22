# Spooling the rows of `returning`

## Step 1. Bound the rows of a write

**Author:** returning-spool

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-spool/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Spool the projected rows on a private connection under the statement's existing budget. Preserve order, errors, transaction behavior, and the lifetime of committed rows. Check telemetry, cleanup, SQLite comparisons, planted faults, and a 300,000-row update.

**Inferred intent:** A caller can request a large result without retaining every row on the Go heap. Exceeding the limit leaves the transaction usable. Disk failure stops the instance.

### What I did

In /internal/engine/returning.go the first row opens a keyless read spool. Inserts, upserts, updates, and deletes project the requested columns after each successful change and propagate a failed insert into the spool. The engine shares the statement's SpoolUsage with the spool and the existing telemetry. Exec still drops the clause after checking its names. Only the test engines without a storage core use a slice.

In /internal/core/readspool.go, SealReturning finishes the spool transaction and prepares its scan before the writer annotates the statement. A deferred close covers failure up to and including commit. On success the rows take ownership and their end closes the spool. I updated the package guides and /docs/todo/operators.md.

### Why

SQLite may need the writer's TEMP database even for rollback. The separate connection keeps that state available. The read spool already uses a pager with a 2,000 KiB cache target, so the engine needs no second buffer or threshold. TestReturningSpoolFiles checks the number of open files with one and 36 rows of 64,000 bytes each, on full, partial, and unread results. The exact spill point depends on page overhead. TestReturningSpoolLimit checks 24 logical bytes at the limit and 25 one byte over it. A temporary sweep with `go test -count=1 -short -overlay=.scratch-returning-spool/boundary.json -run '^TestProbeSpill$' -v .` saw no temporary file through 26 rows and one from row 27 through 36.

### What worked

A temporary overlay ran `go test -count=1 -overlay=.scratch-returning-spool/search.json -run '^TestSearchReturning$' -v ./internal/engine`. All 792 writes matched SQLite across 24 rounds of autocommit, commit, and rollback. Each round inserted keys out of order, upserted, updated through a secondary index and primary-key range, provoked unique constraint errors, and deleted rows. The comparison checked the final state after each round.

I ran `go test -count=1 -overlay=.scratch-returning-spool/measure.json -run '^TestMeasureReturning$' -v ./internal/engine` before and after the change. The overlay inserted 300,000 rows of an integer primary key and 32-byte text. It timed `update t set v = v returning *` in an explicit transaction, measured the live heap after forced GC before reading, timed a full drain separately, and rolled back. It sampled HeapAlloc every 5 ms. Go's heap excludes SQLite's C memory and includes the simulated store. These are single runs on a shared machine.

| Measurement | Before | After |
| --- | ---: | ---: |
| Query | 1.919 s | 2.600 s |
| Drain | 0.030 s | 0.368 s |
| Logical bytes spooled | 0 | 14,991,744 |
| Initial heap | 36,414,968 | 36,421,848 |
| Peak sampled heap | 164,485,168 | 70,545,584 |
| Live heap before drain | 107,317,816 | 36,490,064 |

A repeat after the review fix started with 36,438,600 bytes and peaked at 71,754,960, with 36,508,624 live before drain. The query took 6.634 s and the drain took 0.422 s. The spool used the same bytes. The timings varied with machine load.

### What didn't work

Before implementation, `go test -short -count=1 -run '^TestReturningSpool' .` reported `Expected "2", but got ""` on the span, `Expected "true", but got "false"` on the spill, and `Expected "s4ql: the instance has stopped" (type *errors.errorString), but got "<nil>" (type <nil>)` on the injected fault.

I planted each fault in a separate Go overlay with `go test -count=1 -short -timeout=90s -overlay=.scratch-returning-spool/NAME.json -run '^TestReturningSpoolCASE$' PACKAGE`. None is in the build.

- order, SQLite, ./internal/engine. Inverting the scan gave `Expected "1,11", but got "2,7" (type string) at index 0`.
- rollback, Rollback, ./internal/engine. Leaving unread rows alive at rollback gave `row after rollback`.
- keep, Limit, `.`. Releasing the savepoint on failure gave `Expected "2", but got "4" (type int64) at index 0`.
- leak, Files, `.`. Omitting the close gave `Expected "2", but got "3" (type int)`. The VFS reported one file still open.

### What I learned

The draw determines how to read the insertion numbers, independently of the values of the keys after an update. Expressions and aliases in RETURNING are still refused. Computations in defaults and SET still happen while the statement runs.

### What was tricky

A committed standalone write can give its rows even when the instance closes or stops. A sealed spool therefore checks its own scan for errors without checking the instance's current state. TestReturningSpoolReadFault injects a real read failure after publication, sees the stop, and verifies the committed deletion by replay in a fresh cache. In an explicit transaction, the connection refuses further statements with rows open. Ending the transaction closes unread rows or cuts the engine's active iterator with ErrTxDone. At the driver boundary database/sql closes the rows before ending the transaction.

### What warrants review

The Codex reviewer identified a path that an explicit rollback test missed. `go test -count=1 -short -timeout=90s -run '^TestReturningSpoolLeaseLost$' .` gave `row after lease rollback`. The lease task can end the transaction without closing its rows, and by the next row the instance can have the lease again. The engine now checks that particular transaction's loss before giving a row. This also fixes the in-memory path. The reviewer asked for a state check after each unread result and a distinction between an unrelated stop and a failure of the spool itself. I added both.

The first `make lint` reported ``internal/engine/returning_test.go:682:4: Error return value of `rows.All` is not checked (errcheck)``. The rollback test now checks the iterator's error too. Build, vet, lint, and 50 race-enabled repetitions of the new tests passed after review.

`go test -p 1 -count=1 -timeout 30m ./internal/engine/ ./internal/core/ ./internal/sql/...` passed except for TestEquivalent, which gave `no such mutant: internal/engine/returning.go newReturned constant: len(data)-1 => len(data)-2`. I removed the five stale entries for the old slice operations and the insert's add call in /internal/sql/mutation/equivalent.txt. `go test -count=1 -timeout 30m ./internal/sql/mutation` then passed. Browser compilation, the short driver suite, and the separate SQLite crosscheck passed. The 100-seed simulation passed before and after the lease fix.

The differential test with 400 sequences per profile passed in 43m25s. It started before the lease change. The full engine suite, additional SQLite comparisons, and race checks ran after that change.

### Future work

The lead runs the Claude and Gemini reviews. CI runs Chromium. SQLite chooses the spill point, so repeat the boundary measurement after changes to the pager settings or the SQLite version.

## Step 2. Keep small results in memory, and end the rows with the transaction

**Author:** returning-fix

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-fix/brief.md and carry it out.

**Interpretation:** A review of step 1 found no wrong answer and no leak, and four points. A one-row `returning` in a transaction cost close to double. Neither the loss of the lease nor a stop was reported as it should be at the end of open rows. No test noticed a spool that a failure leaves open. Fix the four, plant faults for each, and measure.

**Inferred intent:** The bound on memory of step 1 should cost nothing for the small results that most statements have, and the two places where rows can now be must not be distinguishable by a caller.

### What I did

`DB.NewReturningSpool` in /internal/core/readspool.go makes a spool that keeps its encoded rows in a slice up to a number of bytes. The first row past that opens the database and moves the rows there. `Put` charges the budget before it decides where the row goes, so the limit and the telemetry come from the same lines on both paths. The engine asks for 64 KiB, and tests set another size with `Engine.SetReturningMemory` in /internal/engine/export_test.go.

`returned.rows` in /internal/engine/returning.go now looks at the stop of the instance and at the loss of the lease before each row and after the last. Rows of a standalone statement are exempt, because the spec says that a statement that committed before the stop is still reported as committed and that its rows are still given.

`TestReturningMemory` runs the same statements with the rows in memory, in a database, and moved at sizes one byte under, at, and one over one, two, and six rows, with and without limits, and compares rows, order, errors, events, state, and annotations. It also compares drawn statements with SQLite. `TestReturningFiles` counts the open files after a unique violation at the last row and after a failed commit. `TestReturningStop` and `TestReturningLeaseLost` read none, some, and all of the rows before the end. I corrected the docs that still said that these rows have no bound.

### Why

Step 1 said that the engine needs no buffer because SQLite's pager keeps a small database in memory. That holds for files and not for time: opening the database and preparing its statements is what costs.

The slice holds encoded rows and not values, because the budget counts encoded bytes, which say little about the size of the Go values, and because moving the rows to the database is then a plain insert of the bytes.

I measured the threshold with one binary each for 0, 16, 64, 256, and 1,024 KiB, the median of five runs, in microseconds per statement in a transaction, on a shared machine with a load of about 37:

| Rows | 0 | 16 KiB | 64 KiB | 256 KiB | 1,024 KiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 | 91.7 | 53.2 | 56.4 | 54.4 | 51.3 |
| 10 | 358 | 228 | 288 | 245 | 234 |
| 100 | 1,531 | 1,468 | 1,338 | 1,293 | 1,261 |
| 1,000 | 13,362 | 13,325 | 13,876 | 11,243 | 10,700 |
| 5,000 | 67,609 | 65,962 | 62,925 | 62,007 | 55,188 |

Everything above 0 removes the cost of a small result. From 100 rows on the differences are within the spread of the runs. So 64 KiB is enough, and it bounds what each open result holds.

### What worked

Three trees, `main`, the first commit of the branch, and this one, the median of five interleaved runs:

| `update t set v = v ... returning *` | `main` | Step 1 | Step 2 |
| --- | ---: | ---: | ---: |
| 1 row in a transaction, of 10,000 statements | 103 us | 195 us | 105 us |
| 1 row standalone, of 2,000 statements | 908 us | 952 us | 993 us |
| 100 rows in a transaction | 1.01 ms | 1.63 ms | 1.17 ms |
| 10,000 rows in a transaction | 103 ms | 147 ms | 159 ms |
| 300,000 rows in a transaction | 3.82 s | 4.59 s | 4.63 s |
| Peak Go heap at 300,000 rows | 166 MB | 52.8 MB | 52.9 MB |

The standalone statements vary by more than their differences (807 to 1,144 us). Two searches of 4,000 drawn statements each against SQLite, each statement with its memory drawn among none, 20 to 419 bytes, and no bound, found no difference. SQLite failed 1,081 of the 8,000, and s4ql gave the same errors.

### What didn't work

My first version of the comparison passed and tested almost nothing. It inserted its rows with one `insert` of six rows, which s4ql refuses with `s4ql: not supported: second row (at offset 24)`, so every later statement ran on an empty table, the same on both paths. The search against SQLite failed on the same refusal and gave it away. The test now also pins the spool's rows and bytes of its first statement.

The short suite of the engine failed once: `engine_internal_test.go:1117: Expected "1", but got "0"` in `TestEngine_query`. That test pinned that the rows of a transaction are given after a stop, which the brief changes. It now expects none.

I planted sixteen faults through Go overlays with `go test -count=1 -short -overlay=FAULT.json -run 'Returning|returning' . ./internal/engine ./internal/core`. A test failed for each: `discard` as a no-op in `Conn.write` and in `Conn.writeIn` (`TestReturningFiles`), the check after the last row or before each row removed and the lease or the stop left out of it (`TestReturningLeaseLost`, `TestReturningStop`), rows kept over a rollback, in memory and in a database (`TestReturningSpoolRollback`), rows kept over a close (`TestReturningSpool`), the bytes in memory left out of the usage or out of the budget (`TestReturningSpoolLimit`), a move that drops the first row (`TestReturningSpoolFiles`) or reverses the rows (`TestReturningMemory`), the slice read in the wrong direction (`TestReturningSpoolSQLite`), the boundary off by one (`TestReturningSpool`), and no memory at all (`TestReturningMemory`). None is in the build.

### What I learned

A test that compares two paths of the same engine is blind to a refusal that both give. It needs one absolute expectation.

An update with `returning` never runs a second time for SQLite's error, because SQLite changes its rows in the order of the key, so its rows cannot be charged twice.

### What was tricky

`TestReturningFiles` cannot compare the open files with those before the statement, because the writer keeps temporary files of its own open after a failed update. It runs the same statement through `Exec` first, which has no spool, and requires that `Query` leaves the same number.

### What warrants review

The panel ran on the whole branch. Claude (fable) and OpenAI (gpt-6.3-astra, xhigh, through codex) reviewed. Gemini did not: agy ended after six minutes with `RESOURCE_EXHAUSTED (code 429): Individual quota reached`. A second Claude reviewer took its place, on the branch with the first fixes.

From the reviews I moved the check of the transaction before the read of a row, so that rows of a transaction that has ended cannot cause a disk fault that stops a recovered instance. I gave the comparison a seed that draws forward, since both of its seeds drew backward, closed the databases of the limit test as it goes, inlined the constant of the threshold, and corrected comments and docs. The first Claude reviewer reported that a replayed update charges its rows twice. I wrote a test for it, which passed without a fix, and `build.changeOrder` shows why, as above.

I left two points. A context that ends while the last row is written does not fail the statement, which was so before this branch and is a legal order of the two events. The slice of rows without a limit stays for the test engines that have no storage core.

### Future work

An error in reading the rows, such as the loss of the lease, is in no event of the statement, whose event is logged before the rows are given. The core logs the stop, and the transaction logs its end.

## Step 3. Merge the buffered sort, and share its buffer

**Author:** returning-merge

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-merge/brief.md and carry it out.

**Interpretation:** #365 put a memory buffer in front of the read spool for sorts while this branch put one in front of the spool of `returning`. Merge the two without changing what either does, use one buffer where that is certain, let the generated checks draw the memory of `returning` too, and show all of it with planted faults, seeds, and measurements.

**Inferred intent:** One place to get the charge, the move, and the release right, and no path of `returning` that the generated checks never take.

### What I did

I merged `main` at fbe82327. `DB.NewReturningSpool` now lives in /internal/core/spoolbuffer.go and uses `spoolBuffer`. `ReadSpool.Put` charges a row once, `putBuffered` compares it with the limit, `spill` opens the database and moves the rows, and `Close` drops the buffer, for a sort and for a `returning` alike. The `held`, `holding`, `memory`, and `backward` fields and the second `spill` are gone. A backward read reverses the rows at the seal.

`engine.ReturningMemoryOf` in /internal/engine/export_test.go draws 64 KiB, 0, or 40 bytes from the seed that draws the limit of the sort, independently of it. The instances of the tests and the engines of the simulation use it.

A second merge took the joins of #366. It conflicted in /conn_test.go, where both sides added tests at one place, and in the roadmap and the README of the engine.

### Why

The two buffers still differ in one thing. A `returning` holds its rows encoded and a sort holds them as values with keys. I kept both forms. The caller can keep the result of a `returning` open, and /internal/core/README.md says that small values take over ten times the memory of their encoding. Encoding the rows of a sort would cost time for each row that a small sort gives back at once. The encoded rows have a slice of their own in the buffer, so a buffered row of a sort is no larger than before.

### What worked

The memory of `returning` changed no statement. /internal/sql/stmt/stmttest is identical in both parents and the merge, and its pinned digests pass. The planted bugs `dropLast`, `oldValues`, and `rowsOfFailed` were found by the same 150, 162, and 67 of the first 200 seeds in both parents and in the merge, seed for seed.

A count in a scratch copy showed which paths the checks take. In 20 sequences per profile of `TestDifferential`, 1,180 results of `returning` ended in memory, 613 went to the database from the first row, and 105 moved there after some rows. In 20 seeds of `TestSimulation` the counts were 1,199, 613, and 121.

I measured both parents and the merge in turns, with 15 runs of 10,000 statements each in a write transaction on a table of 10 rows. Medians in microseconds, with the limits set to 64 KiB and 1 MiB:

| Statement | `main` | This branch before | Merged |
| --- | ---: | ---: | ---: |
| `update ... returning *` of one row | 44.7 | 45.6 | 43.9 |
| Alias sort of 10 rows | 22.1 | 19.7 | 20.7 |

`main` still held the rows of a `returning` in a plain slice, and this branch still sorted in Go without a spool. The ranges overlap in both rows (36 to 50, and 16 to 24).

### What didn't work

`TestReturningMemory` required 64 KiB of an instance of the tests, which now draws its memory. It asks a plain `engine.New` instead.

My first planted fault for rows after a rollback was in `ReadSpool.Close`. It failed `TestReturningSpool` and others, but not the test of the rollback, so it showed nothing about a rollback. I planted it in `Conn.leaveEnd` instead.

`go test ./internal/sqlite/crosscheck/...` from the root gave `FAIL ./internal/sqlite/crosscheck/... [setup failed]`, because the directory is a module of its own.

### What I learned

The planted faults went in through Go overlays. A dropped row at the move failed `TestReturningSpool` and five more for `returning`, and `TestBufferedReadSpool` and three more for the sort. Bytes reserved or counted a second time at the move failed `TestReturningSpool` and `TestReturningMemory`, and `TestBufferedReadSpool` and `TestEngine_sortBuffer`. A row given after a rollback, from memory and from the database, unread and in a running loop, failed `TestReturningSpoolRollback` each time. None is in the build.

### What was tricky

After a move the buffer is gone, and with it, in my first version, the knowledge that the spool belongs to a `returning`. A read before the seal was refused in memory and allowed after a move. The engine never reads before the seal, but the two sides must not differ. The spool now knows its kind itself.

### What warrants review

The panel ran on the merged branch. Claude (fable) and OpenAI (gpt-6.3-astra, xhigh, through codex) found nothing lost in the merge and no serious fault. Both reported the read before the seal, which I fixed with a test. Gemini did not finish: agy ended with `RESOURCE_EXHAUSTED (code 429): Individual quota reached`.

I dropped the claim that a replayed update charges its rows twice. It came up in step 2 as well, and `build.changeOrder` gives an update with `returning` no replay.

The other point that I left is that the test engine with its tables in memory still keeps the rows of a `returning` in a plain slice. The place to look is `putBuffered`, `spill`, and `nextBuffered` in /internal/core/spoolbuffer.go.

### Validation

On the merge with #365: the differential test with `-sequences 400` in 22m13s, the simulation with 100 seeds in 7m14s, the tests of both features 20 times under `-race`, and three times under the address sanitizer in a Linux container, `TestEngine_wideSortLimit` among them. The sanitizer ran before the fix from the review. With 1,000 seeds, `unsortedAlias` was found by 162, `descAscends` by 116, `tiesForward` by 37, `listBeforeLimit` by 151, and `keyFailsLate` by 93, the numbers of `main`. `rowsOfFailed` was found by 375, `oldValues` by 785, and `dropLast` by 727. After the merge with #366 I ran the build, vet, lint, the browser's compilation, and the short suites again.

### Future work

The sorts of grouped queries still open a database at once, as step 2 of the sort's diary says.
