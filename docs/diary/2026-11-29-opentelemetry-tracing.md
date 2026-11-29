# Diary: OpenTelemetry tracing

The first of three pieces of OpenTelemetry tracing: the option `s4ql.Options.TracerProvider`, the tracer handed to the S3 client, the storage core, and the engine, and one span of s4ql's own for each request to S3, in `internal/store/s3store`. The spans of the core and of the engine are later pieces, by other builders.

## Step 1: the requirements

**Author:** builder (otel-s3)

### Prompt Context

**Verbatim prompt:** You build the first of three pieces of OpenTelemetry tracing for the Go repository `maragudk/s4ql` (module `maragu.dev/s4ql`): a SQL database whose truth is a log of commit objects in S3, with a local SQLite cache, a storage core in `internal/core`, its own SQL engine in `internal/engine`, an S3 client in `internal/store/s3store`, and a `database/sql` driver as the only public API (`s4ql.go`, `conn.go`). Read `AGENTS.md` at the root and `docs/spec.md` first; their rules bind you. Use the skills `fabrik:go` before touching Go, `fabrik:observability` for the instrumentation, and `fabrik:diary` for the diary.

**Setup.** You are in a worktree of your own. `git fetch origin`, `git reset --hard origin/main`, `git branch -m otel-s3`. Scratch and temporary files go in `/Volumes/990/s4ql/otel-s3/` (set `GOTMPDIR` and `TMPDIR` to a `tmp` directory there); delete only that directory at the end. Start a new diary file `docs/diary/2026-11-29-opentelemetry-tracing.md`, with the requirements below as the context of step 1, and write a step as you go. Commit as you go.

**What exists.** s4ql has no OpenTelemetry dependency. It logs one wide structured event per unit of work through `log/slog` to `s4ql.Options.Logger` (`s4ql.go` around line 297), which is handed to the driver, the core (`core.Options.Logger`), the engine, and `s3store`. In `s3store`, the event `store_request` is logged once per `Get`, `Create`, or `Swap` at one place (`request.end` in `internal/store/s3store/telemetry.go` around lines 46 to 68; a `Get` ends when its content is read, `content.go` around 95), with `operation`, `store.key`, `outcome` (ok, not_found, exists, changed, checksum, too_large, not_sent, unknown, unexpected, failed, incomplete), `store.bytes`, `duration.total`, `http.status_code`, `store.request_id`, `attempts`, `error`. The client (`s3store.go` around 160 to 235 and 540 to 590) uses the AWS SDK for Go v2 with its own `net/http` transport forced to HTTP/1.1, `aws.NopRetryer{}`, and an SDK middleware that counts attempts through an `httptrace` hook and reads the request ID.

**Decided with the product owner (do not reopen):**
- Tracing is opt-in through a new field `s4ql.Options.TracerProvider` of type `trace.TracerProvider` (`go.opentelemetry.io/otel/trace`). Nil means no tracing at all: use the no-op provider (`go.opentelemetry.io/otel/trace/noop`). Never use the global provider (`otel.Tracer`, `otel.GetTracerProvider`). One instrumentation scope, named `maragu.dev/s4ql`.
- Every outbound request to S3 gets exactly one span of s4ql's own, made in `s3store`. Not the SDK's built-in tracing (`smithyoteltracing`, about 10 spans per request), not `otelaws`, not `otelhttp`. No trace context is injected into the requests to S3.
- The `slog` events stay exactly as they are (names, attributes, levels). They are logged with a context that carries the span, so that an application's handler can add trace and span IDs. No `otelslog` bridge. No metrics.
- Later pieces, by other builders after you: spans in the core (commit, lease, catch-up, checkpoint) and in the engine (statement, transaction). You do not make those spans, but you plumb the tracer to where they will need it.

**What to build.**
1. The dependency: `go.opentelemetry.io/otel` and `go.opentelemetry.io/otel/trace` at the newest stable version, API only in code that is not a test. The SDK (`go.opentelemetry.io/otel/sdk`, for `sdk/trace/tracetest`) only in tests. Use one `semconv` package version for attribute keys; the author's other library uses `go.opentelemetry.io/otel/semconv/v1.43.0`, so use that one if the OTel version you take ships it, otherwise the newest it ships, and say which. Report exactly what `go.mod` gains, direct and indirect.
2. `s4ql.Options.TracerProvider`, documented in the style of the other fields, and the tracer handed on to `s3store`, to the core (`core.Options`), and to the engine, beside the logger, so that the next two builders touch only their own package. In the core and the engine it is stored and not yet used; if the linter objects to that, find the smallest honest arrangement and say what you did.
3. One span per `Get`, `Create`, and `Swap` in `s3store`:
   - Names `s3.get`, `s3.create`, `s3.swap`; kind client; started when the request starts, as a child of whatever span the caller's context carries; ended at the one place where `store_request` is logged, so span and event agree on outcome and duration.
   - Attributes: everything the event carries, under the semantic-convention key where one exists (for example `aws.s3.bucket`, `aws.s3.key`, `cloud.region`, `http.response.status_code`, `aws.request_id`, `server.address`) and otherwise under the same key as in the event (for example `outcome`, `attempts`). Add `network.protocol.version` as observed from the response, not from the configuration. Record the mapping from event keys to span keys in the notes (see below).
   - A span event for each time the request is written to the wire (from the `httptrace` hooks that are there, plus what is needed): the number of the send, whether the connection was reused, and the remote address; and one for the first byte of the response. The purpose: when a store answers a conditional write in a way that suggests the write arrived twice, the span shows how many times the client sent it. Keep it to these few events.
   - Errors: `span.RecordError(err)` and `span.SetStatus(codes.Error, "<operation> failed")` with a short fixed text, for failures only. Expected outcomes are not errors and leave the status unset: `not_found` on a get, `exists` on a create, `changed` on a swap. Decide the others by what the outcome means and list your choice.
   - With no provider set, the cost stays negligible: guard anything costly with `span.IsRecording()`, and add no `httptrace` hook that exists only for span events when the span is not recording. Measure with a benchmark of one request against the fake server, with and without a provider, and report both.
4. Tests, with `tracetest.SpanRecorder` behind an SDK provider that is passed through the options (no global state, so tests can run in parallel): one span per request with the right name, kind, parent, attributes, and status, for every outcome the package's tests can produce; the send events; the observed protocol version; no span and no change in behaviour when the provider is nil; the `store_request` event's record has a context that carries the span. One test through the public API (`s4ql.Open` with a `TracerProvider`) showing that the S3 requests of a write are in the trace of the span that the caller's context carries. Tests never skip except under `-short`, and never depend on timing: run new tests with `-count=50` and under `-race`.
5. The tests against a real bucket (find them: `TestClient_realBucket` and any others that CI runs with credentials): give them a recorder, and when a subtest fails, write the spans of that subtest (name, attributes, events, start and duration) to the test's log, so that a failure in CI leaves a record of what went over the wire. You cannot run these: nothing runs against a real bucket locally, and the file `.env` is never read or copied. Make the helper testable against the fake server, and test it there.
6. Notes: a new file `docs/todo/tracing.md` with what is decided (the list above), the mapping of keys, and what remains (core spans, engine spans). Replace the paragraph "Open: OpenTelemetry, traces, and metrics." in `docs/todo/storage-core.md` (around line 13) with a pointer to it, and add the new file to the index in `docs/todo.md`. Do not touch `README.md`, `docs/spec.md`, or `site/`.

**Constraints.** `internal/simlint` forbids `context.Background`, `context.TODO`, and real-clock timeouts in library code; time comes from `host.Host`. Check what it says about the packages you touch and keep it green. The repository also builds for the browser (build tag `s4ql_browser`, see the `Makefile`); make sure that build still compiles and that its tests that you can run locally for the touched packages pass. JSON only with `encoding/json/v2`. Do not change `internal/simulator` beyond what is needed to compile.

**Checks before landing.** `go build ./...`, `go vet ./...`, the linter as the `Makefile` runs it, `go test -count=1 . ./internal/store/... ./internal/core/ ./internal/engine/` and `-race` for the root package and `./internal/store/...`. This change does not affect the generated checks or the simulations, so do not run them at the nightly's sizes, and do not run mutation testing.

**Self-review and landing.** Review your own diff once done, as your definition says. Then push the branch, open a pull request with `gh pr create --reviewer markuswustenberg` (title and body in plain words; bullet points; no "Summary" header, no test-plan or CI section; no attribution lines of any kind in commits or the pull request; write messages through a single-quoted here-document so backticks survive; package-qualified identifiers in backticks). Wait for the checks of your last push: count them with `gh pr checks <n> --json bucket`, and merge only with at least 29 checks, all in the bucket `pass` or `skipping`; an empty list means "not run yet"; no pipe between a check and the command that depends on it. Do not end your run while checks are pending. A failing check: read its log; fix it if your change caused it; rerun once only if clearly unrelated (say why). Merge with `gh pr merge <n> --merge`, confirm `MERGED` with `gh pr view <n> --json state`, delete the remote branch if GitHub did not. If the tests against the real bucket fail in CI, do not rerun blindly: read the spans your new helper logged and report them.

**Other rules.** Never use the word "eval" anywhere in a shell command, also not inside quoted text. Do not interact with any outside project or service (no issues, comments, stars). Do not touch other worktrees.

**Report** in at most 25 lines, self-contained: the pull request and its merged state, the checks; what `go.mod` gained; the span names and the mapping of keys in short; which outcomes count as errors; the benchmark numbers with and without a provider; anything you decided that this brief left open; anything you could not do or that deviates from it.

**Interpretation:** add the OpenTelemetry API as a dependency, an option for a tracer provider on the public options, a tracer of the one scope `maragu.dev/s4ql` handed down to the S3 client, the core, and the engine, and one client span per request to S3 that ends where the request's event is logged; test it with a recorder behind an SDK provider, give the tests against a real bucket a record of their spans on failure, and write the notes.

**Inferred intent:** when a store misbehaves in production or in CI, such as a conditional write that seems to have arrived twice, the trace shows what the client sent and when, beside the wide events that are there already, at no cost to an application that does not trace.

### What I did

Read `AGENTS.md`, `docs/spec.md`, the client in `/internal/store/s3store/`, its fake and its tests, the options of the root package, of `internal/core`, and of `internal/engine`, and how the connector hands the logger down (`/s4ql.go`, `/conn.go`). Found the tests against a real bucket: `TestClient_conformance`, `TestClient_realBucket`, and `TestClient_core` in `/internal/store/s3store/s3store_test.go`, and `TestOpen_realBucket` in `/s4ql_test.go`. `TestLoad` in `/internal/store/s3test/s3test_test.go` uses the SDK's client directly, not `s3store`, so it makes no span of s4ql's.

### Why

The span must end where the event is logged, so the place and the data of `request.end` decide the design.

### What worked

The client already has one place where a request starts (`Client.start`) and one where it ends (`request.end`), and one SDK middleware per call that sees the request after it is signed, so the span fits in without a new path.

### What didn't work

Nothing yet.

### What I learned

OpenTelemetry for Go is at v1.47.0, which ships `semconv/v1.43.0` as its newest semantic conventions, so the version that the author's other library uses is available.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

None yet.

## Step 2: the option, the tracer handed down, the spans of `s3store`, and the record of the tests against a real bucket

**Author:** builder (otel-s3)

### Prompt Context

**Verbatim prompt:** (the requirements of step 1)
**Interpretation:** build items 1 to 6 of the brief, review them, and run the checks before landing.
**Inferred intent:** one span per request to S3 that agrees with its event, at negligible cost without a provider.

### What I did

- `go get go.opentelemetry.io/otel@v1.47.0 go.opentelemetry.io/otel/trace@v1.47.0 go.opentelemetry.io/otel/sdk@v1.47.0` and `go mod tidy`, here and in the module `/internal/sqlite/crosscheck`, which depends on the library and on `s3test`. Direct: `go.opentelemetry.io/otel`, `go.opentelemetry.io/otel/trace`, `go.opentelemetry.io/otel/sdk`, all v1.47.0. Indirect: `github.com/cespare/xxhash/v2` v2.3.0, `github.com/go-logr/logr` v1.4.4, `github.com/go-logr/stdr` v1.2.2, `github.com/google/uuid` v1.6.0, `go.opentelemetry.io/auto/sdk` v1.2.1, `go.opentelemetry.io/otel/log` v1.47.0, `go.opentelemetry.io/otel/metric` v1.47.0. Attribute keys come from `go.opentelemetry.io/otel/semconv/v1.43.0`, the newest that v1.47.0 ships.
- `s4ql.Options.TracerProvider` in `/s4ql.go`, and `Options.tracer`, which makes the one tracer of the scope `maragu.dev/s4ql` (no-op without a provider). `/conn.go` hands it to `core.Options.Tracer` and `engine.Options.Tracer`; `Options.connector` to `s3store.Options.Tracer`. The internal packages take a `trace.Tracer`, not a provider, so the scope's name is written once. The core keeps it in its options (defaulted in `withDefaults`), the engine in a field; the linter did not object to either.
- In `/internal/store/s3store/s3store.go`, `Client.start` starts the span with the same `time.Now` as the event; `request.trace`, the middleware that counted attempts, adds the hooks `GotConn`, `WroteHeaders`, and `GotFirstResponseByte` for the events `send` and `first_byte` only while the span records, and reads the address of the store from the signed request and the version of HTTP from the raw answer in the metadata. In `/internal/store/s3store/telemetry.go`, `request.end` logs the event with the context that carries the span, and `request.endSpan` sets the attributes of the end, records the error of a failure, and ends the span at the time the event's duration ends.
- `/internal/store/s3test/trace.go`: `s3test.Trace`, `Spans`, and `WriteSpans`. The tests against a real bucket (`TestClient_conformance`, `TestClient_realBucket`, `TestClient_core`, `TestOpen_realBucket`) record each subtest's spans; `TestClient_conformance` now makes a client for each subtest, so that a failure writes only its own spans.
- Tests: `TestClient_spans` (one case for each outcome, 20 cases, plus a reused connection, a read sent twice, no trace context in the requests, and no span without a tracer), `TestTrace` (the helper on the fake, with a `testing.TB` whose cleanups and failure are the test's own), `TestClient_protocolVersion` (an internal test whose canned answer is HTTP/1.0), `TestOptions_TracerProvider` in the root package (a write through `s4ql.Open` on a small object store in memory), and `BenchmarkClient_Get`.
- depguard rules in `/.golangci.yml`: the SDK only in tests and in `s3test`, and the package `go.opentelemetry.io/otel` (the global provider) nowhere. A probe file showed both firing.
- The notes: `/docs/todo/tracing.md`, the pointer in `/docs/todo/storage-core.md`, the index in `/docs/todo.md`, and two lines in `/internal/store/s3store/README.md`.

### Why

The span ends in `request.end`, so its outcome and duration are the event's by construction, and the tests compare them for every outcome.

### What worked

- The first run of the span tests failed only on one case, and the failure printed the spans through the new helper, which showed the cause at once:

  ```
  s3.create ... status=Error "create failed"
  	attributes: ... outcome="unknown" store.bytes=4 attempts=1 network.protocol.version="0.0"
  ```

  A request whose connection is cut has an empty `http.Response` in the SDK's metadata. The version is now taken only from an answer whose `ProtoMajor` is not 0.
- `go test -count=1 -short . ./internal/store/... ./internal/core/ ./internal/engine/` and `go test -count=1 -short -race . ./internal/store/...` pass. The new tests pass `-count=50`, also under `-race`, and `-count=30 -race` while `go test -race ./internal/core/` ran beside them. `make lint` and `make check-browser` pass.

### What didn't work

- `go build ./...` after the first `go get`: `missing go.sum entry for module providing package github.com/google/uuid (imported by go.opentelemetry.io/otel/sdk/resource)`. `go mod tidy` fixed it.
- `out.RawResponse undefined (type "github.com/aws/smithy-go/middleware".FinalizeOutput has no field or method RawResponse)`: a middleware of the step Finalize sees no raw answer. `awsmiddleware.GetRawResponse(metadata)` has it, also for an answer that the SDK fails, because `AddRawResponse` sets it before the error is returned.
- `golangci-lint`: `SA1019: (go.opentelemetry.io/otel/attribute.Value).Emit is deprecated: Use [Value.String] instead.`
- Without credentials, `go test` without `-short` fails `TestClient_conformance`, `TestClient_realBucket`, `TestClient_core`, `TestOpen_realBucket`, and `TestDeleteOld_realBucket` with "the tests against a real bucket cannot run", as they should. They were not run.
- The harness refused shell commands with Python here-documents or several commands in a row, as "too complex to verify that it stays inside the worktree"; edits went through the editor instead.

### What I learned

- `tracetest.SpanRecorder.Started` gives the spans that have not ended too, which is what a test that hangs or fails mid-request needs in its record.
- The no-op tracer returns the parent's span when the context carries a span that does not record, so the event's context is the caller's span without a provider, as the tests show.

### What was tricky

- `GotConn` runs on the caller's goroutine and `WroteHeaders` on the transport's write loop, so the connection of the next attempt is kept under a mutex in the request.
- The key of a request that the client refuses may not be valid UTF-8, and OTLP's strings must be; the span's key replaces such bytes (found by the review).

### What warrants review

- The outcomes that count as errors: exactly those whose event is at Warn. `not_found` on a swap and `incomplete` on a read are not errors, by that rule.
- `server.port` defaults to 443 or 80 by the scheme where the URL has no port (found by the review).
- `TestOptions_TracerProvider` asserts at least two creates and two swaps in the caller's trace, not exactly, because a renewal of the lease could come between.

### Future work

The spans of the core and of the engine, as `/docs/todo/tracing.md` lists them.

## Step 3: self-review

**Author:** builder (otel-s3)

### Prompt Context

**Verbatim prompt:** (the requirements of step 1, "Self-review and landing")
**Interpretation:** review the diff with competing reviewers, fix what matters, and land.
**Inferred intent:** catch what the builder cannot see in its own work.

### What I did

Ran the skill `code-review` at the level medium over the branch. It found no bug of weight and four nits, all fixed: the key of a refused request with bytes that are not UTF-8 on the span (now replaced, with a case in `TestClient_spans`); no `server.port` for an endpoint without a port (now 443 or 80 by the scheme, tested in `TestClient_protocolVersion` on `http://store.invalid`); `realClient` not closing the clients that it now makes for each subtest (now closed in a cleanup that runs before the spans are written); and a doc comment of `newConnector` that was not rewrapped.

### Why

The review reads the diff without my assumptions.

### What worked

Every finding came with a scenario that could be checked against the code, and each was real.

### What didn't work

Nothing.

### What I learned

The fake's explicit port hid the missing default port; a canned client on an endpoint without a port shows it.

### What was tricky

Nothing.

### What warrants review

Nothing beyond step 2.

### Future work

None.
