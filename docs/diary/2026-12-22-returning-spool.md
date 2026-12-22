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
