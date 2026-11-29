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
