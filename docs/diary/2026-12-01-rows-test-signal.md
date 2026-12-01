# Diary: a channel signal in place of the sleep poll in `TestRows`

Pull request #231 replaced two polls in the root package's tests with channel signals. A review found a weakened assertion in one half and a test-only hook in the driver's production code in the other. The lead decided to keep the `rows_test.go` half with a repaired assertion and to drop the `conn.go` half.

## Step 1: repair the assertion, drop the close hook, prove it

**Author:** land-f builder

### Prompt Context

**Verbatim prompt:** "## Part 2: #231 (`refactor/driver-deterministic-tests`), a fix, then merge

It replaces two polls in the root package's tests with channel signals. The review found three things; the lead decided all three:

1. **Keep the `rows_test.go` half, and repair its assertion.** The sleep poll with a one-minute bound becomes a channel that `panickyHandler.Handle` closes after the first "panic" record. But `is.Equal(t, 1, len(log.lines.of("panic")))` now runs the moment the first line is written, so a second "panic" line is caught only half the time (on `main` always). Fix: assert that count (again, or only) after `readersFree(t, db)`. The reviewer tried it: both planted faults caught 20 of 20.
2. **Drop the `conn.go` half.** The new field `onCloseStart` on `connector` is the first test-only hook in the driver's production code, it adds mutants (one equivalent), and the `runtime.Gosched()` poll it replaces has no time bound, so it broke no rule. Put `conn.go`, `export_test.go`, and the part of `conn_test.go` that used `OpenStoreClosing` back to what `origin/main` has (`git checkout origin/main -- <file>` where the whole file's diff is this change; check first).
3. **Remove the dead branch** `case <-t.Context().Done()` in the test that keeps its channel: that context is cancelled only after the test body returns, so the branch never fires and promises a message that never comes. A missing signal then ends in `go test`'s timeout, which is deterministic; say so in a comment of one line at the wait."

**Interpretation:** rework the branch of #231 so that only the `rows_test.go` change remains, with the count of panic lines asserted once the close has ended, and with a plain receive in place of the `select`.

**Inferred intent:** remove the last timing bound from `TestRows` without losing the check that exactly one panic line is logged, and without a hook in production code.

### What I did

Made `fix-231` from `origin/refactor/driver-deterministic-tests` and merged `origin/main`. The diffs of `/conn.go`, `/export_test.go`, and `/conn_test.go` against `origin/main` were each entirely the close hook and its use, so I restored all three with `git checkout origin/main -- conn.go export_test.go conn_test.go`. In `/rows_test.go` the `select` became `<-panicked` with a one-line comment that a missing signal ends in `go test`'s timeout, and `is.Equal(t, 1, len(log.lines.of("panic")))` moved to just after `readersFree(t, db)`.

To prove the moved assertion, I planted a second `r.c.log.ErrorContext(ctx, "panic", ...)` right after the first in the recover of the row loop in `/rows.go` and ran `go test -count=20 -v -run '^TestRows$/should_not_raise_a_panic_at_the_end_of_the_loop_when_database' .`: 20 of 20 runs failed with `rows_test.go:365: Expected "1", but got "2" (type int)`. Then I took the fault out.

### Why

`readersFree` returns only once it holds every connection of the pool, which comes after the rows' close has ended and the row loop has logged, so every panic line the loop can log is in the log by then. Asserting there catches a second line every time, as the poll on `main` did, without the poll's bound of a minute.

### What worked

Checks with the fault removed: `go test -count=1 -short .` plain and with `-race`, `go test -count=50 -run '^(TestRows|TestReturning)$' .` plain (27 s) and with `-race` (243 s), `go vet .`, and `make lint` all passed.

### What didn't work

Nothing failed in this step apart from the planted fault, which was meant to.

### What I learned

The subtest's name contains `database/sql`, and `go test -run` splits a pattern at slashes into levels, so a pattern that names the subtest stops before the slash. It still selects only that subtest.

### What was tricky

Keeping the assertion in both places would have been allowed, but the first one adds nothing: it can only see the first line, and the second sees every line.

### What warrants review

The order in `/rows_test.go`: `<-panicked`, `log.arm(false)`, `readersFree`, then the count. Disarming before `readersFree` matters, because the log must not panic at the statements that the rest of the subtest runs.

### Future work

None.
