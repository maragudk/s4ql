# Diary: the spans of the storage core

The second of three pieces of OpenTelemetry tracing: spans of s4ql's own in the storage core, `/internal/core`, for a commit, a change of the lease, a catch-up, and a checkpoint, on the tracer that the first piece handed to `core.Options.Tracer`. The first piece, the spans of the requests to S3, is in `/docs/diary/2026-11-29-opentelemetry-tracing.md`; the engine's spans are a third piece, built at the same time by another builder.

## Step 1: the requirements

**Author:** builder (otel-core)

### Prompt Context

**Verbatim prompt:** You build the second of three pieces of OpenTelemetry tracing for the Go repository `maragudk/s4ql` (module `maragu.dev/s4ql`): a SQL database whose truth is a log of commit objects in S3, with a local SQLite cache, a storage core in `internal/core`, its own SQL engine in `internal/engine`, an S3 client in `internal/store/s3store`, and a `database/sql` driver as the only public API. Your piece: spans in the storage core. Another builder works at the same time on the engine's spans (statement, transaction) in `internal/engine` and the driver; stay out of those. Read `AGENTS.md` at the root and `docs/spec.md` first; their rules bind you. Use the skills `fabrik:go` before touching Go, `fabrik:observability` for the instrumentation, and `fabrik:diary` for the diary.

**Setup.** You are in a worktree of your own. `git fetch origin`, `git reset --hard origin/main` (main is at e03b69b6 or later), `git branch -m otel-core`. Scratch and temporary files go in `/Volumes/990/s4ql/otel-core/` (set `GOTMPDIR` and `TMPDIR` to a `tmp` directory there); delete only that directory at the end. Your diary is a new file `docs/diary/2026-11-29-tracing-core.md` (not the existing tracing diary, which the other builder must not conflict with); your notes go in a new file `docs/todo/tracing-core.md`, with one line in the index `docs/todo.md`. Commit as you go.

**What exists (read it first).** Piece 1 is merged (#195): `docs/todo/tracing.md` holds the decisions, `docs/diary/2026-11-29-opentelemetry-tracing.md` the story. `s4ql.Options.TracerProvider` is the opt-in; nil means no tracing; the global provider is never used (a lint rule forbids it, and allows the OTel SDK only in tests and `internal/store/s3test`). `core.Options` already holds a `trace.Tracer` (nil means no-op) that nothing uses yet. `s3store` makes one client span per request (`s3.get`, `s3.create`, `s3.swap`) as a child of the span in the caller's context; read how it does it (`internal/store/s3store/telemetry.go`): the span takes the event's start and end times, `store_request` is logged with the context that carries the span, and an outcome is an error exactly when its event is logged at Warn. `internal/store/s3test` has helpers `Trace`, `Spans`, `WriteSpans` for tests. The core logs wide events through `log/slog` (names and attribute keys in `internal/core/telemetry.go`): `commit`, `lease`, `catch_up`, `checkpoint`, `refusal`, `unknown_outcome`, `busy`, `stop`, `transaction_ended`.

**Decided with the product owner (do not reopen):**
- One span per unit of work that has an event today, and nothing finer: a commit to the log, a change or renewal of the lease, a catch-up, a checkpoint. The phases of a commit (spool, upload, swap, cache) stay attributes with their durations on the commit span; they are not child spans. Nothing per row or per change.
- All background work is traced. Every renewal of the lease, every watch of the manifest, every catch-up, take, and release is a trace of its own, with its S3 requests as children.
- The `slog` events stay exactly as they are (names, attributes, levels). They are logged with a context that carries the span. No metrics, no `otelslog` bridge.

**What to build.**
1. Spans named `s4ql.commit`, `s4ql.lease`, `s4ql.catch_up`, `s4ql.checkpoint`, kind internal, each started when its unit of work starts and ended where its event is logged, with the event's start and end times as piece 1 does, so span and event agree. The context handed on to the store carries the span, so that the S3 request spans become its children.
2. Attributes: what the event carries, under the same keys (including `db.prefix` and `instance.id`), except: `duration.total` is not copied (the span has its duration), and the durations of phases are float64 milliseconds under the event's key with the suffix `_ms` (for example `duration.spool_ms`). Use a semantic-convention key only where one exactly fits (`semconv/v1.43.0`, as piece 1). Record the mapping in your notes.
3. Errors: a span has status Error, with `RecordError` and the fixed text "<unit> failed", exactly when its event is logged at Warn or Error. Otherwise the status stays unset. A lost lease, a refusal, an empty commit: decide by the event's level and list the result.
4. **Background work has root spans.** The lease task runs on a context derived with `context.WithoutCancel` from the context that was given to `core.Open` (`internal/core/core.go` around line 366), so it still carries the span of whoever opened the database. No span of background work may be a child of that span, or of any statement's span: start each background unit with `trace.WithNewRoot()`. Every S3 request that background work makes must sit under such a root span. Where a background S3 request has no enclosing event today (for example a watch of the manifest that finds nothing new, if that is so), add the smallest sensible span for that unit (such as `s4ql.watch`), with the few attributes that say what it found, and say in the report what you added. Where the same unit runs because a caller asked (for example a catch-up or a checkpoint inside a caller's commit, if that happens), it is a child of the caller's span, by its context.
5. The events without a duration (`refusal`, `busy`, `stop`, `transaction_ended`, `unknown_outcome`) get no span of their own. If one of them is settled inside a span that exists (for example the settling of an unknown outcome inside a renewal), its facts may go on that span as attributes; do not add span events unless a fact would otherwise be lost, and say what you chose.
6. Cost: with no tracer the core does what it does today; guard anything costly with `span.IsRecording()`. The core runs under a deterministic simulation and `internal/simlint` forbids `context.Background`, `context.TODO`, and the real clock in library code: time comes from `host.Host`. Keep simlint green, keep the simulation deterministic (it runs with no tracer), and take span times from the same clock as the events.
7. Tests, with a `tracetest.SpanRecorder` behind an SDK provider whose tracer is passed through `core.Options` (no global state): for each unit, the span's name, parent, attributes, and status for the outcomes the core's tests can produce; a commit's span is a child of the caller's span; every background span is a root and none is in the trace of the span that the context of `Open` carried (test exactly this, with a span in that context); background S3 work sits under a background root (use a store wrapper that starts a span per call, or the pattern of the public-API test in `s4ql_test.go`); the events are logged with a context that carries their span; nothing changes when the tracer is nil. Tests never skip except under `-short` and never depend on timing: use `testing/synctest` or the repository's scheduler as the core's other tests do, and run new tests with `-count=50` and under `-race`.

**Checks before you report.** `go build ./...`, `go vet ./...`, `make lint`, the browser build's compile check (`make check-browser`), `go test -count=1 ./internal/core/ .` and `-race` for both. Because you touch the commit and lease paths, run the core's simulation once at the nightly's size: read `.github/workflows/nightly.yml` for the commands that cover `internal/core` (the simulation and its planted bugs) and run those, saying what each cost. Do not run the engine's long checks or mutation testing.

**Do not land.** Review your own diff as your definition says, commit everything, and stop: do not push and do not open a pull request. An independent reviewer goes through the branch before it lands.

**Other rules.** Commit messages in plain words through a single-quoted here-document (package-qualified identifiers in backticks, no attribution lines of any kind). JSON only with `encoding/json/v2`. Never use the word "eval" anywhere in a shell command, also not inside quoted text. Never read or copy `.env`; run nothing against a real bucket. Do not touch `internal/engine`, `conn.go`, `rows.go`, `tx.go` of the root package, `internal/simulator`, `site/`, `README.md`, `docs/spec.md`, or other worktrees. If you find that you need a change in one of them, stop and report it.

**Report** in at most 25 lines, self-contained: the branch and its last commit; the spans, their parents, and the mapping of keys in short; which outcomes are errors; what you added for background requests without an event; the long runs with results and durations; anything you decided that this brief left open; anything you could not do or that deviates from it.

**Interpretation:** give each unit of work of the core that has an event with a duration a span that agrees with its event in time, attributes, and failure; keep the lease task's work out of the trace of the caller of `Open`; cover every request of the lease task with a span; change nothing for an instance without a tracer.

**Inferred intent:** an operator who traces an application can see what the core did inside a commit, and what it does in the background, as traces of their own, without the events changing and without a cost when tracing is off.

### What I did

Read `/AGENTS.md`, `/docs/spec.md`, `/docs/todo/tracing.md`, `/internal/store/s3store/telemetry.go`, and the core's `telemetry.go`, `core.go`, `lease.go`, `catchup.go`, `checkpoint.go`, and the commit in `tx.go`, to find every place where a unit of work starts, sends requests, and logs its event.

### Why

The spans have to end exactly where the events are logged, so every path of every unit had to be known first, also the paths without an event that still send requests.

### What worked

The events already had one stopwatch for each unit (`stopwatch` in `telemetry.go`), started where the unit starts and read where its event is logged, so the span could live in the stopwatch.

### What didn't work

Nothing failed in this step.

### What I learned

The lease task sends requests in three places that have no event: a watch of the manifest that finds the holder alive, the read that settles swaps of unknown outcome (`resumeLocked`), and a take whose swap is refused or gets no answer. A release by `DB.Close` that finds the manifest not naming the instance has no event either.

### What was tricky

The event of a take counts its duration from before the read of the manifest, so the take's span had to start before the read, although the read is a watch.

### What warrants review

Nothing yet.

### Future work

None from this step.

## Step 2: the spans, the tests, and the notes

**Author:** builder (otel-core)

### Prompt Context

**Verbatim prompt:** (the brief of step 1)
**Interpretation:** build what step 1 found.
**Inferred intent:** as in step 1.

### What I did

- `/internal/core/telemetry.go`: the stopwatch reads the host's wall clock at its start when the instance traces, and holds the unit's span. `stopwatch.trace` starts it (kind internal, `db.prefix` and `instance.id`, the start time, `trace.WithNewRoot` on request), `stopwatch.endSpan` ends it at the start plus what the monotonic clock measured, with the event's attributes (`spanAttrs`), and the status Error and `RecordError` at Warn and above; `DB.finish` logs the event and ends the span. `DB.spanFacts` puts the facts of an event without a span on the span of its context. The span names and their rules are in the doc comment of `spanCommit`.
- `/internal/core/core.go`: `DB.tracing` is false for the no-op tracer, and then the core reads no wall clock and starts no span. The lease task's context drops the span of `Open` (`trace.ContextWithSpanContext` with an empty span context).
- `/internal/core/lease.go`, `catchup.go`, `checkpoint.go`, `tx.go`: each unit traces itself and ends through `finish` or `endSpan`. `lose` and `settledEvent` add their facts (`lease.transition`, `lease.holder`; `unknown.*` and `commit.name`). The watch and the settling got spans `s4ql.watch` and `s4ql.settle`.
- `/internal/core/telemetry_test.go`: `TestSpans`, with `s3test.Trace`, a store wrapper `tracedStore` that starts a span per request, and `checkTrace`, which checks every span and event of a subtest. The slog recorder of the tests now keeps the span ID of each event's context.
- `/docs/todo/tracing-core.md`, a line in `/docs/todo.md`, and the section on events in `/internal/core/README.md`.

### Why

One helper for every unit keeps span and event from drifting apart: both take the same attributes and the same end, read once.

### What worked

Taking the span's end as wall-at-start plus the monotonic duration makes the span's duration equal the event's `duration.total` exactly, which the tests compare. Removing the stripping of the context in `Open`, as a check of the tests, failed three subtests, among them "store.swap is in the trace of the span of Open".

### What didn't work

- The first run of `TestSpans` failed in two subtests with `telemetry_test.go:659: s4ql.commit is a root`: a commit whose caller has no span is a root, which `checkTrace` had not allowed for. The check was wrong, not the code.
- `go test -count=50 -run 'TestSpans|TestEvents' ./internal/core/` failed in several runs with `store.swap is not a child of a span of the core`: the subtest slept exactly one minute, the moment of the third renewal, and read the spans while the renewal was in flight. `elapse` now sleeps and then calls `synctest.Wait`, and that subtest sleeps 50 seconds.
- `go vet` refused `is.Equal(t, float64(d)/..., attrs[key+"_ms"])`: "type any of attrs[key + "_ms"] does not match inferred type float64 for T"; fixed with `is.Equal[any]`.
- `go test -count=1 ./internal/core/ .` fails in the root package with `s3test: the tests against a real bucket cannot run: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are set neither in the environment nor in .../.env`, as it must without credentials; the brief forbids a real bucket, so the root package ran with `-skip realBucket`.
- The harness refused two long shell commands that wrote files through here-documents ("this command is too complex to verify that it stays inside the worktree"); the edits went through the edit tool instead.

### What I learned

The SDK implements `trace.WithNewRoot` by putting an empty span context into the context before it reads the parent, so dropping the span of the lease task's context makes every unit of the task a root by itself, and `WithNewRoot` on top changes nothing.

### What was tricky

Which units are roots: a renewal is the top of a step of the lease task, but also runs inside a settling and inside a catch-up (`keepLease`), where it is a child. It takes its parent from its context, which works because the task's context carries no span.

### What warrants review

`stopwatch.endSpan` and the paths that end a span without an event, in `acquire`, `resumeLocked`, `renewLocked`, and `release`.

### Future work

None beyond step 3.

## Step 3: self-review, its fixes, and the long runs

**Author:** builder (otel-core)

### Prompt Context

**Verbatim prompt:** (the brief of step 1: "Review your own diff as your definition says")
**Interpretation:** two competing reviewers over `git diff origin/main...HEAD`, then fix what holds.
**Inferred intent:** land a branch whose spans can be trusted.

### What I did

Two reviewers went through the diff independently. Both found, among others:

- **A take renamed from a watch.** A try to take the lease started as `s4ql.watch` and was renamed `s4ql.lease` with `SetName` when it sent the take. A sampler decides at the start, so one that drops `s4ql.watch`, which the notes proposed for the volume of watches, dropped every take; both confirmed it with a sampler. Now the watch and the take are two spans: the take starts as of the same moment, in a trace of its own beside the watch's, with only its swap or create as a child, and the watch ends with the outcome `taking`. `rename` is gone.
- **A close counted as a failure.** A watch, a take, or a settling whose request a close cut off had the status Error, while a catch-up ended by a close is no failure. `DB.failedLevel` now gives Info then, so the span has no status and carries the error as the attribute `error`.
- **A second clock read.** `unknown.duration_ms` read the monotonic clock again; it now takes the event's duration.
- **A span never ended** under the planted bug `ignoreCheckpointError`; it now ends.
- **An event logged without attributes.** `finish` logged even when the attributes had not been built because nothing wanted them; with a level that changes between the two checks, a `commit` event without attributes came out. `finish` now logs only an event with attributes.
- **Test gaps.** The bubble's store has no latency, so every duration was 0 and the comparison of span and event was vacuous; the commit's upload is now held for 300 ms, and the test requires `duration.upload_ms` to be 300 and the span to last 300 ms. Nothing checked that every started span ended; `checkTrace` now does, after `synctest.Wait`. The production default, a tracer with a logger at Info, was never run; a subtest now shows that the spans of a commit, a checkpoint, and a renewal get their attributes while their events are dropped (reducing `wanted` to the logger's answer fails it). New subtests also cover a tracer that samples nothing, a watch that fails, and a watch that a close cuts off (making `failedLevel` always Warn fails it).
- **Comments.** Comments that listed the callers of `lose`, `settledEvent`, `renewLocked`, and `catchUp`, and "as the S3 client does" in the test, now say what the code does with its context. A wrapped line of the events' doc comment was rewrapped, and the README's "reads no clock" became "reads no wall clock for a span".

The long runs, after the first commit of the spans, at the nightly's size: `S4QL_SIM_SEEDS=1000 S4QL_TEST_SHARD=$i/4 core.test -test.run '^TestSimulation_plantedBugs$' -test.timeout 150m -test.v` for the four shards of `simulation-core` in `/.github/workflows/nightly.yml`, run in parallel from `/internal/core` with a binary built by `go test -c`. All four passed, in 769, 831, 938, and 905 seconds of wall time, about 16 minutes in all, with 5,000 seconds of user time and 2,050 of system time together. The fixes of this step change only what happens with a tracer, apart from one lock of `DB.mu` in `failedLevel`, which touches no host; the package's default run, with its simulation of each seed twice, ran again after them.

### Why

The reviewers' findings on the rename and on the close were real behaviour; the test gaps meant that the comparison of span and event, the heart of the agreement, was not being shown.

### What worked

Mutating the code by hand against the new subtests (`wanted` without the span, `failedLevel` always Warn) showed that they can fail.

### What didn't work

Nothing failed in the fixes; the first runs of the new subtests passed.

### What I learned

With `synctest`, a test that sleeps to a moment at which the code under test also wakes reads its state while that code runs; `synctest.Wait` after the sleep is what makes the state settle.

### What was tricky

The take's span: its event counts the read, but the read belongs to the watch. Starting the take's span as of the watch's start, beside it, keeps both the agreement with the event and a name that a sampler can see.

### What warrants review

- Left as they are, with the reason: the `root` parameter of `stopwatch.trace`, which both reviewers called redundant beside the stripped context (the brief asked for `WithNewRoot`; it is kept on the watch, the take, the settling, and the release after a stop, and a renewal and a catch-up take their parent from their context); the single-use names `attrUnknown*` and `span*`, kept because the package keeps every name of an event and an attribute in `telemetry.go`; the detection of the no-op tracer by its type, so another tracer that records nothing costs a clock reading and a context for each unit; a `lease` event with `outcome` `failed` that has no `duration.total` still gets its unit's span, which ends at the failure; a step of the wall clock during a unit can put a request's span, which ends at `time.Now()`, outside its parent's.
- Outcomes that no test produces: a take that is refused or unknown, a renewal in conflict, a release that fails or finds nothing to release, a catch-up that fails, a checkpoint that fails, is held back, or is busy, a settling that lands or loses, `committed_and_stopped`, and a loss found by a commit.

### Future work

- `/docs/todo/tracing.md` still says that the core's spans are not built and that the core does not use its tracer; it is shared with the engine's builder, so the lead updates it after the merge.
- Whether a watch that finds nothing new should keep its span is open for Markus, in `/docs/todo/tracing-core.md`.
