# Diary: tests of the outcomes of the spans of the storage core

An independent review of #196, the spans of the storage core, found the code correct, but found that many outcomes of the spans had no test. For two of them, removing the call that ends the span failed no test. This task closes those gaps and makes two small changes that the review also asked for.

## Step 1: a test for each untested outcome, and the two small changes

**Author:** builder (otel-core-tests)

### Prompt Context

**Verbatim prompt:** You close test gaps in the OpenTelemetry tracing of the storage core of the Go repository `maragudk/s4ql` [...] **What to do.** Add tests (in the style of `TestSpans`, with the core's script store and its faults such as `conflict` and `drop`, and `testing/synctest` or the scheduler as the neighbours do) that for each outcome below assert the span's name, that it ended, its `outcome` attribute, its status, and its parent or root-ness: 1. A take of the lease that ends with `unknown` [...] 2. The release in `DB.Close` that finds the manifest not naming this instance, `not_holder` [...] 3. A take that is refused (`conflict`): status unset. 4. A renewal that ends in `conflict` [...]: Error. 5. A release that fails: Error. 6. A catch-up that fails (a `drop` on the gets of commit objects): by its level. 7. A checkpoint that fails, is held back, or is busy [...]. 8. A settle that finds the swap landed, and one that finds the lease lost: status unset. 9. A loss of the lease found inside a commit: its facts are on the commit's span. For each new test, check that it fails when the matching call that ends or marks the span is removed [...]. Two small code changes, also from the review: (a) `failedLevel` [...] make it lazy if that is simple and obviously equivalent [...]. (b) A stop after a failed checkpoint is logged with the context of a span that has already ended [...]; fix the order if that is simple, without changing the events (names, attributes, levels) or their order.

**Interpretation:** Write a subtest for each of the nine outcomes, prove each with a mutant of the call that ends or marks its span, make `failedLevel` lazy, and log the stop after a failed checkpoint with a live span, with the events unchanged.

**Inferred intent:** Make the tracing of the core trustworthy by tests that fail when it breaks, without changing the behaviour of the core.

### What I did

I added twelve subtests to `TestSpans` in `/internal/core/telemetry_test.go`. All of them run in a bubble of `testing/synctest`, use the `tracedStore` and the `checkTrace` of their neighbours, and check each span's name, outcome, status, and parent or root. Since `spansNamed` returns only ended spans, finding a span also shows that it ended. The scenarios:

- A take with no answer: a `drop` on the create of the manifest. The span is a root with status Error, and the next try takes the lease.
- A take cut off by a close: a `hang` on the create, then `Close`. The take's span has no status, has its error as the attribute `error`, and has no span event. The take leaves `unsure` set, so the release of Close reads the manifest, finds none, and ends its span with `not_holder`, as a child of the span of Close, with `attempts` 1 and no event `lease`. This one scenario covers outcomes 1 and 2.
- A take refused (`conflict` on the create), and a renewal in conflict (`conflict` on the swap, after which the read finds the manifest unchanged). Its children are `store.swap store.get`.
- A failed release: swaps of the manifest dropped, and a stop for a local failure of the spool. The one try of the lease task fails as a root. Close then tries until the lease would have run out, fails, and returns an error, and its span is a child of the span of Close.
- A catch-up that a close ends (gets of commit objects dropped, then `Close`): status unset, with the error as an attribute. A catch-up that ends for a lost lease: the test overwrites the manifest with a holder "another" through `newHandLog(...).publishBytes`, and the renewal in `keepLease` finds the loss. The catch-up has status Error, and the renewal with `lease.transition` `lost` is its child.
- A failed checkpoint, with `checkpointFaults` and a WAL sync fault as in `TestDB_checkpoint`. The checkpoint fails, is a child of the commit `committed_and_stopped`, and the event `stop` carries the commit's span. Held back (a read open across a commit) and locked (a commit from inside a scan) have no status, and both are children of their commit.
- Busy needs cgo, so I added the span's checks to the existing `TestDB_checkpoint_busy` in `/internal/core/checkpoint_cgo_test.go` and gave it a tracer.
- A settling that fails, then finds the swap landed: the swap of the commit sticks, the gets of the manifest are dropped, and the test then delivers the stuck swap. The settling that finds the lease lost has `lease.transition` `lost`, `lease.holder` b, and `unknown.outcome` `lease_lost` on its span.
- A loss inside a commit: the scenario of `tx_test`, "should report a commit as not committed when another instance took the lease". The commit holds the lock of the manifest, so no renewal can find the loss first. The commit's span carries `lease.transition` and `lease.holder`, and the event `lease` lost carries the commit's span.

Change (b) is in `/internal/core/checkpoint.go`: the checkpoint keeps the context it was given as `unit`, from before its span starts, and calls `d.stop(unit, ...)`. The order of the events stays as it was: the checkpoint's event, then the stop.

Change (a) is in `/internal/core/telemetry.go`: `DB.failedLevel` became `stopwatch.failedLevel`, which calls `stoppedError` (and so takes `DB.mu`) only when `s.recording()`. `endSpan` ignores the level of a unit without a span that records, so the two are equivalent. The three call sites in `/internal/core/lease.go` call it on their own stopwatch.

### Why

The review found that these outcomes had no test. A span that never ends, or ends with the wrong status, would have passed CI.

### What worked

The script store covered every scenario except busy without any new tool. The test for (b) failed before the fix, `Expected "24eec50ad243dd6f", but got "4a0ff444610d156e" (type trace.SpanID)`, and passed after it. Fifteen mutants, run by a Python script in `/Volumes/990/s4ql/otel-core-tests/mutate.py`, removed or changed each call that ends or marks one of these spans, and every one of them failed at least one new subtest. The simulation's five hashes of all traces were the same before and after: `ae21bb56...`, `66969225...`, `4d9d50f7...`, `c63cfa4b...`, `ac1cd746...`.

### What didn't work

The first run of the mutants did not build for four of them. Removing a call left variables unused: `internal/core/lease.go:805:2: declared and not used: outcome`, `internal/core/catchup.go:52:3: declared and not used: outcome`, `internal/core/checkpoint.go:59:2: declared and not used: unit`, `internal/core/lease.go:546:17: declared and not used: err`. I gave each of them a `_ =` and ran them again. My first try at the busy check used `busy[0]` after an `is.Equal` on the length, and `is.Equal` does not stop the test, so under the checkpoint mutant the index panicked and killed the binary before `TestSpans` ran. I rewrote it with the helper `last`, which failed to compile: `cannot call last (variable of type map[string]any)`, because that test has a local variable named `last`. It now checks the lengths with `t.Fatalf`. Even so, under the mutant that drops the checkpoint's `finish`, the busy test panics at its existing line 83, `checkpoints[len(checkpoints)-1]` with no events. So I ran that mutant against `TestSpans` alone, and it failed five subtests there.

### What I learned

A take that gets no answer leaves `unsure` set, so Close always reads the manifest afterwards, and that is the natural way to get to `not_holder`. A commit in `publish` holds the lock of the manifest through its retries, so the commit itself always finds a loss of the lease that happens meanwhile, and that makes the scenario deterministic.

### What was tricky

The settling that finds the swap landed has a race unless the gets of the manifest fail too. Otherwise the first settling reads the manifest unchanged and renews before the test delivers the stuck swap. Dropping the gets makes the first settling fail, which also covers the outcome `failed` of a settling.

### What warrants review

Check the claim that (a) is equivalent in `stopwatch.endSpan`: a nil span returns at once, and a span that does not record ends without reading the level. Check that the stop in (b) now carries the span of the commit or the catch-up, whose span is still open at that moment, since `finish` runs in their defers.

### Self-review

I ran the code-review skill at medium over `main...HEAD`. It found the three code changes correct and reported four findings. I fixed three nits in the tests. The test of a loss inside a commit now has a defer that clears the script store and waits for the commit's goroutine, so a failure before the wait cannot leave the goroutine blocked in the bubble. The test of a catch-up that a close ends now asserts that there is exactly one catch-up span. The busy test now looks for the commit whose span is the checkpoint's parent, instead of taking the last commit. The fourth finding I left alone: a renewal whose swap a close cuts off ends with `unknown` at Warn, so its span has status Error, unlike a take or a settling that a close cuts off. That is not a bug of this step. A renewal has an event, and the agreed rule is status Error exactly when the event is at Warn, so changing it would change the event's level and so the behaviour of the core. After the fixes, the tests passed 50 times, also under `-race` and with the machine under load, and `make lint` reports 0 issues.

### Future work

Whether a renewal that a close cuts off should log at Info and leave its span's status unset, as the catch-up does, is a question for the lead. It changes an event's level, so it belongs in a step of its own.
