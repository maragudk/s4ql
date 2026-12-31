# Tracing

The piece of work OpenTelemetry tracing. Its first step, the option, the tracer handed down, and the spans of the requests to S3, was built on 2026-11-29; the diary is `docs/diary/2026-11-29-opentelemetry-tracing.md`.

## What is decided

Decided with Markus before the work started:

- **Opt-in, through one option.** `s4ql.Options.TracerProvider`, of the type `trace.TracerProvider` of `go.opentelemetry.io/otel/trace`. Nil means no tracing at all, through the no-op provider of `go.opentelemetry.io/otel/trace/noop`. The global provider (`otel.Tracer`, `otel.GetTracerProvider`) is never used. There is one instrumentation scope, `maragu.dev/s4ql`.
- **One span of s4ql's own for each request to S3,** made in `internal/store/s3store`. Not the SDK's own tracing (`smithyoteltracing`, about ten spans for each request), not `otelaws`, not `otelhttp`. No trace context is sent to S3.
- **The events stay as they are.** The `log/slog` events keep their names, attributes, and levels. They are logged with a context that carries the span of their unit of work, so that an application's handler can add the trace and span IDs. No bridge to the logs of OpenTelemetry (`otelslog`), and no metrics.
- **The core and the engine get spans of their own,** by other builders: see below.

## Built in the first step

- **The tracer.** The root package makes one `trace.Tracer` of the scope `maragu.dev/s4ql` from the provider of the options (`Options.tracer` in `s4ql.go`), and hands it to `s3store.Options.Tracer`, `core.Options.Tracer`, and `engine.Options.Tracer`, beside the logger. The internal packages take the tracer, not the provider, so that the name of the scope is written once. Each of them takes nil as the no-op tracer. The core keeps it in its options and makes its spans with it, and the engine keeps it in a field and makes its spans with it.
- **The span of a request.** `s3.get`, `s3.create`, or `s3.swap`, of the kind client, a child of the span that the context of the call carries. It starts when the request starts, in `Client.start`, and ends in `request.end`, where the event `store_request` is logged, with the same start and end, so that the span's duration is the event's `duration.total`. A read ends when its content is closed, as its event does.
- **Errors.** A request whose event is at Warn has failed: its span records the error (`span.RecordError`) and has the status Error with the text "get failed", "create failed", or "swap failed". These are the outcomes `checksum`, `too_large`, `not_sent`, `unknown`, `unexpected`, and `failed`, but for a request that the close of the instance cut off (2027-01-01): it has the outcome `unknown` or `failed`, its event is at Info, and its span has the error as the attribute `error` and no status. The core ends the contexts of its tasks at a close with the cause `store.ErrCallerClosed`, which is how the client knows; a request that the store answered with an error, or that failed before the close or by its timeout, stays a failure. Every other outcome leaves the status unset: `ok`; `not_found` of a read and of a swap, `exists` of a create, and `changed` of a swap, which are the store's definite answers that the write was not applied, as `store.Store` describes; and `incomplete`, a read whose content the caller closed before its end.
- **Events of a span.** `send` each time the transport writes the request's headers, with `attempt` (1, 2, and so on, as the event's `attempts` counts them), `connection.reused`, `network.peer.address`, and `network.peer.port`; and `first_byte` for the first byte of an answer, with `attempt`. A write that the store answers as if it arrived twice shows here how many times the client sent it.
- **Cost without a provider.** The hooks of `net/http/httptrace` for the events, the attributes, and the address of the store are added only while the span records. `BenchmarkClient_Get` in `internal/store/s3store` measures one read against the fake, with and without a tracer. On the Mac Mini on 2026-11-29, five runs of 3 seconds each: 61.1 to 61.6 µs, 36.5 KB, and 510 allocations a read without a tracer, and 63.9 to 64.2 µs, 40.9 KB, and 539 allocations with an SDK provider that records every span and exports none.
- **The tests against a real bucket.** `s3test.Trace` records the spans of a test with an SDK provider of its own and writes them to the test's log if the test fails: name, IDs, start, duration, status, attributes, and events. `TestClient_conformance`, `TestClient_realBucket`, and `TestClient_core` in `internal/store/s3store`, and `TestOpen_realBucket` in the root package, record each subtest's spans so. The SDK is in tests and in `internal/store/s3test` only, which only tests import, and depguard keeps it out of the rest, and the global provider out of everything (`.golangci.yml`).

### The keys of the span

The attribute keys are those of the semantic conventions of OpenTelemetry where one exists, from `go.opentelemetry.io/otel/semconv/v1.43.0`, and otherwise the key of the event.

| Event `store_request` | Span |
| --- | --- |
| `operation` | `operation`, and the name `s3.<operation>` |
| `store.key` | `aws.s3.key`, with each byte that is not valid UTF-8 replaced by U+FFFD |
| `outcome` | `outcome` |
| `store.bytes` | `store.bytes` |
| `duration.total` | the span's start and end |
| `http.status_code` | `http.response.status_code`, only if an answer came |
| `store.request_id` | `aws.request_id`, only if the store gave one |
| `attempts` | `attempts` |
| `error` | the event `exception` of `span.RecordError`, only for a failure |

The span also has `aws.s3.bucket`, `cloud.region` (the region of the configuration), `server.address` and `server.port` (from the URL of the request that was sent, so also an endpoint that the SDK's default chain gave, with 443 or 80 for a URL without a port; none for a request that was not sent), and `network.protocol.version` (from the answer, such as `1.1`; none without an answer). `store.bytes` keeps its own key: the semantic conventions' `http.request.body.size` and `http.response.body.size` count the bytes of a body on the wire, and `store.bytes` the bytes of content that the call wrote or that the caller read.

## What remains

- **Built: spans of the storage core,** for a commit, the lease, catch-up, and a checkpoint of the cache, on `core.Options.Tracer`, with the events of the core logged with the context of their span: see [tracing-core.md](tracing-core.md).
- **Built: spans of the engine,** for a statement and a transaction, on `engine.Options.Tracer`, with the events `statement` and `transaction` logged with the context of their span: see [tracing-engine.md](tracing-engine.md).
