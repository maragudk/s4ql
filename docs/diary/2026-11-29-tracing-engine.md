# Diary: the spans of the engine

The third of three pieces of OpenTelemetry tracing: one span for each statement and one for each transaction that spans statements, in `internal/engine`, with the text of the statement without its literals. The first piece, the option and the spans of the requests to S3, is in `docs/diary/2026-11-29-opentelemetry-tracing.md`; the second, the spans of the storage core, is built at the same time by another builder.

## Step 1: the requirements

**Author:** builder (otel-engine)

### Prompt Context

**Verbatim prompt:** You build the third of three pieces of OpenTelemetry tracing for the Go repository `maragudk/s4ql` (module `maragu.dev/s4ql`): a SQL database whose truth is a log of commit objects in S3, with a local SQLite cache, a storage core in `internal/core`, its own SQL engine in `internal/engine` (with its own SQL parser under `internal/sql`), an S3 client in `internal/store/s3store`, and a `database/sql` driver as the only public API (`s4ql.go`, `conn.go`, `tx.go`, `rows.go`). Your piece: spans for statements and transactions. Another builder works at the same time on the core's spans (commit, lease, catch-up, checkpoint) in `internal/core`; stay out of that package. Read `AGENTS.md` at the root and `docs/spec.md` first; their rules bind you. Use the skills `fabrik:go` before touching Go, `fabrik:observability` for the instrumentation, and `fabrik:diary` for the diary.

**Setup.** You are in a worktree of your own. `git fetch origin`, `git reset --hard origin/main` (main is at e03b69b6 or later), `git branch -m otel-engine`. Scratch and temporary files go in `/Volumes/990/s4ql/otel-engine/` (set `GOTMPDIR` and `TMPDIR` to a `tmp` directory there); delete only that directory at the end. Your diary is a new file `docs/diary/2026-11-29-tracing-engine.md` (not the existing tracing diary, which the other builder must not conflict with); your notes go in a new file `docs/todo/tracing-engine.md`, with one line in the index `docs/todo.md`. Commit as you go.

**What exists (read it first).** Piece 1 is merged (#195): `docs/todo/tracing.md` holds the decisions, `docs/diary/2026-11-29-opentelemetry-tracing.md` the story. `s4ql.Options.TracerProvider` is the opt-in; nil means no tracing; the global provider is never used (a lint rule forbids it, and allows the OTel SDK only in tests and `internal/store/s3test`). The engine already holds a `trace.Tracer` (nil means no-op) that nothing uses yet. `s3store` makes one client span per request as a child of the span in the caller's context; read how it does it (`internal/store/s3store/telemetry.go`): the span takes the event's start and end times, the event is logged with the context that carries the span, and an outcome is an error exactly when its event is logged at Warn. The engine logs wide events through `log/slog` (`internal/engine/telemetry.go`): `statement` (logged in `report.end`; a query's ends when its rows are closed) with `statement.kind`, `statement.table`, `statement.sql` (at debug only), `transaction.kind`, `statement.position`, `statement.access`, `statement.index`, `statement.rows_read`, `statement.rows`, `outcome`, `sqlite.code`, and more; and `transaction` (`internal/engine/tx.go` around lines 81 to 97) with `transaction.kind`, `transaction.end`, `transaction.statements`, `transaction.writes`, `outcome`, and more. No argument and no value of a row is ever logged.

**Decided with the product owner (do not reopen):**
- One span per statement, also inside a transaction, and one span per explicit transaction. Nothing finer: nothing per row, per expression, per subquery, or per index lookup.
- A statement's span carries its SQL text with every literal replaced by `?`. Arguments and values of rows are never recorded, anywhere.
- The `slog` events stay exactly as they are (names, attributes, levels). They are logged with a context that carries the span. No metrics, no `otelslog` bridge.

**What to build.**
1. A span `s4ql.statement` per `statement` event: started where the statement's work starts (`Conn.Exec`, `Conn.Query`, and each statement of `Conn.ExecAll`, whatever makes one event today), ended where its event is logged, with the event's start and end times as piece 1 does. Kind client. Its parent is the span in the context of the call that ran the statement. The context handed on to the core carries the span, so that a commit and its S3 requests become its descendants. The name is fixed; the kind of statement is an attribute.
2. A span `s4ql.transaction` per explicit transaction (begin to commit or rollback), kind internal, parent the span in the context of the begin. A statement in autocommit gets no transaction span. The commit of an explicit transaction runs under the transaction's span (the driver's `Tx.Commit` has no context and uses the one saved at the begin: make that one carry the transaction's span). A statement inside the transaction keeps the parent that its own context gives it; it is not re-parented under the transaction's span. Check what the events say for the transaction that a statement in autocommit runs in, and make no span for it.
3. Attributes: what the event carries, under the same keys, except `duration.total` (the span has its duration) and `statement.sql`. Add from the semantic conventions (`semconv/v1.43.0`, as piece 1): `db.system.name` with the value `s4ql`, `db.operation.name` (the kind), `db.collection.name` (the table, when there is one), and `db.query.text`. Record the mapping in your notes.
4. `db.query.text`: the statement's text with every literal (number, string, blob, and whatever else the lexer of `internal/sql` treats as a literal value; decide `null`, `true`, `false` and say what you chose) replaced by `?`, whitespace between tokens collapsed to one space, comments dropped, and cut to at most 1000 bytes on a rune boundary. It is made from the tokens of s4ql's own lexer, never by a regular expression over the text. Text that the lexer cannot read is not recorded at all: the attribute is absent. For several statements in one call, each span has only its own statement's text. Compute it only when the span is recording. Test it with a table of cases and with a property test (the repository uses Hegel, `hegel.dev/go/hegel`; see `docs/todo/hegel.md` and the tests named `TestHegel_*`): for any text the lexer accepts, the result lexes again, contains no literal token, and has the same sequence of tokens that are not literals. Add a fuzz test if the package has that pattern.
5. Errors: a span has status Error, with `RecordError` and the fixed text "statement failed" or "transaction failed", exactly when its event is logged at Warn or Error. Check which outcomes that covers (`sqlite_error` such as a constraint, `canceled`, `not_supported`, ...) and list them; a rollback that the caller asked for is not an error.
6. Driver: the events `open`, `close`, `stop_seen`, `panic` get no spans. A panic that the driver recovers while a statement's span is open must still end that span, with status Error.
7. Cost: with no tracer the engine does what it does today. Measure a simple read and a simple write through the engine with no tracer and with an SDK provider that records every span, with benchmarks, and report the numbers. The engine runs under a deterministic simulation and `internal/simlint` forbids `context.Background`, `context.TODO`, and the real clock in library code; keep it green and take span times from the same clock as the events.
8. Tests, with a `tracetest.SpanRecorder` behind an SDK provider (no global state): the statement span's name, kind, parent, attributes, text, and status for each kind of statement and for the outcomes the engine's tests can produce; a query's span ends when its rows are closed; several statements in one call give one span each; the transaction span, its parent, and that a commit under it nests there (use a fake core or the public API, whichever the existing tests use); a statement in autocommit has no transaction span; the events are logged with a context that carries their span; nothing changes when the tracer is nil. One test through the public API (`s4ql.Open` with a `TracerProvider`, see the existing one in `s4ql_test.go`) that shows the whole tree of a write in autocommit: the caller's span, `s4ql.statement`, and below it the S3 request spans (the core's commit span arrives with the other builder's branch; do not assert on its absence). Tests never skip except under `-short` and never depend on timing; run new tests with `-count=50` and under `-race`.

**Checks before you report.** `go build ./...`, `go vet ./...`, `make lint`, the browser build's compile check (`make check-browser`), `go test -count=1 . ./internal/engine/ ./internal/sql/...` and `-race` for the root package. Because you touch the path of every statement, run once at the nightly's sizes: `go test -count=1 -p 3 -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 60m ./internal/engine/`, and from `internal/sqlite/crosscheck`: `go test ./drivercheck/`. Say what each cost. Do not run the planted bugs at 1000 seeds, the core's long checks, or mutation testing.

**Do not land.** Review your own diff as your definition says, commit everything, and stop: do not push and do not open a pull request. An independent reviewer goes through the branch before it lands.

**Other rules.** Commit messages in plain words through a single-quoted here-document (package-qualified identifiers in backticks, no attribution lines of any kind). JSON only with `encoding/json/v2`. Never use the word "eval" anywhere in a shell command, also not inside quoted text. Never read or copy `.env`; run nothing against a real bucket. Do not touch `internal/core`, `internal/store`, `internal/simulator` beyond what is needed to compile, `site/`, `README.md`, `docs/spec.md`, or other worktrees. If you find that you need a change in `internal/core`, stop and report it.

**Report** in at most 25 lines, self-contained: the branch and its last commit; the spans, their parents, and the mapping of keys in short; what counts as a literal and examples of the text before and after; which outcomes are errors; the benchmark numbers with and without a provider; the long runs with results and durations; anything you decided that this brief left open; anything you could not do or that deviates from it.

**Interpretation:** give every event `statement` and every event `transaction` of the engine a span of its own that starts and ends with the event, carries its attributes and a text of the statement without literals, and is the parent of what the core does for it; leave the events and the untraced path as they are; test it with a recorder, through the engine and through the public API, and measure what it costs.

**Inferred intent:** an application that traces sees each of its statements and transactions as a span in its own trace, with the commit and the requests to S3 below them, without any value of its data in the trace, and an application that does not trace pays nothing.

### What I did

Read `AGENTS.md`, `docs/spec.md`, `/docs/todo/tracing.md`, the diary of the first piece, `/internal/store/s3store/telemetry.go`, and in the engine `/internal/engine/telemetry.go`, `/internal/engine/engine.go`, `/internal/engine/several.go`, `/internal/engine/tx.go`, and the driver's `/tx.go` and `/rows.go`, with the tests of the driver that make the log panic (`/rows_test.go`).

### Why

The spans must start and end where the events' durations do, so the places where a report is made and where `report.end` and `transaction.log` run decide the design.

### What worked

Every event of a statement has one `report`, and every event of a transaction one `transaction.log`, so a span fits beside each without a new path.

### What didn't work

Nothing yet.

### What I learned

- The engine is given the no-op tracer of `noop.NewTracerProvider` by the root package when the application sets no provider, never nil, so "no tracer" has to be told by the type of the tracer.
- The events' durations come from `host.Monotonic`, a `time.Duration` since an origin, not from a `time.Time`; a span needs a time on the wall clock.
- The driver's tests make the handler of the log panic at the event of a statement (`panickyLog` in `/rows_test.go`). `report.end` sets `ended` before it logs, so a span that ends after the log would never end there.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

None yet.
