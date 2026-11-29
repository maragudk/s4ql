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

## Step 2: the spans, the text without literals, and their tests

**Author:** builder (otel-engine)

### Prompt Context

**Verbatim prompt:** (the requirements of step 1)
**Interpretation:** build items 1 to 8 of the brief in `internal/engine`, with a test through `s4ql.Open`, and the notes.
**Inferred intent:** a span for each event of the engine that agrees with the event, at no cost without a tracer.

### What I did

- `/internal/engine/trace.go`: `Engine.startSpan`, which anchors a span's start on the host's wall clock at the event's start on the monotonic clock (`Wall() + (start - Monotonic())`), and the text without literals, first `queryText`, later `spanQueryText`, made with `token.Next` token by token.
- `report.trace` starts the span of a statement in `Conn.Exec`, `Conn.Query`, and `Conn.execPart`, and returns the context that carries it, which every call below gets. `report.end` starts a span late for a statement that has none, such as one that `Conn.refuse` logs before it ran, or the panic of `Conn.split`. `transaction.trace` starts the span of a transaction once `Begin` or `BeginReadOnly` has succeeded, and `transaction.within` puts it in the context of `Commit`, `Rollback`, and `ending.end`.
- The engine had been given the no-op tracer of the root package; `newEngine` treats it as none.
- The attributes of the event were split out of `report.end` into `report.attrs`, and those of a transaction into `transaction.attrs`, so that the event and the span share one list; `keyValue` converts a `slog.Attr` into an `attribute.KeyValue` of the same type.
- Tests in `/internal/engine/trace_internal_test.go`: `TestQueryText` (cases), `TestHegel_queryText` (1000 cases of a generator of tokens of every kind, and now and then any text), `FuzzQueryText`, `TestReport_span`, and `TestTransaction_span`, on the fake of the operator tests with a spy (`spied`) that records the span of the context of each begin, read, end, commit, and roll back. Two subtests of `TestOptions_TracerProvider` in `/s4ql_test.go` show the tree of a write in autocommit and of a transaction through `s4ql.Open`. `BenchmarkConn_trace` in `/internal/engine/trace_test.go`.

### Why

Starting the span where the report is made, and handing the context down from there, gives the core's calls the span without changing any signature below `Exec` and `Query`.

### What worked

- The property test caught a planted fault at once: with the space for a dropped comment removed (`gap = false` in place of `gap = true`), Hegel shrank to a two-token text and failed.
- Removing `ctx = r.trace(ctx)` from `Conn.Exec`, `Conn.Query`, or `Conn.execPart` by hand fails 12, 4, and 2 subtests, once the spy recorded the contexts of the calls of the database; before it did, the first of these survived (see below).
- `go test -count=50`, also under `-race`, of the new tests passes.

### What didn't work

- `TestQueryText` first expected `-5` to become `- ?`; it becomes `-?`, since the sign and the number touch. The case was wrong, not the code.
- `is.Equal` on `trace.SpanContext`: `"go.opentelemetry.io/otel/trace".SpanContext does not satisfy comparable`. The tests use `SpanContext.Equal`.
- The first loop over the rows in a test of a transaction rolled back twice: `Expected nil error, but got "s4ql: no transaction is open on the connection"`, because the loop gives `ErrTxDone` once more after the roll back.
- `make lint`: `Error return value of rows.All is not checked (errcheck)` for `for range rows.All()`.
- The first version of the tests did not see whether the core's calls got the span: removing `ctx = r.trace(ctx)` from `Conn.Exec` passed every test, since `report.end` then starts the span late with the same parent, and the driver runs `ExecContext` through `ExecAll`, not `Exec`. The spy fixed that.
- `go test ./internal/sql/...` failed in `internal/sql/mutation`: `FuzzQueryText in trace_internal_test.go` (a fuzz test of the engine must be named in `engineLayers` in `/internal/sql/mutation/run.go`), and `no such mutant: internal/engine/telemetry.go report.end condition: r.access != "" => true #5`, because `equivalent.txt` names mutants by their function, and the code had moved to `report.attrs`.
- The harness refused shell commands that joined a here-document with other commands ("too complex to verify that it stays inside the worktree"); edits of test files went through the editor.

### What I learned

- The no-op tracer's `Start` returns the caller's span when the context has one, so an engine that wrongly starts spans on the no-op tracer looks the same from the caller's recorder; only the engine's own state, or a host that refuses the wall clock, shows it.
- A span that a sampler drops still has a valid span context, so the event of such a span is logged with a context that carries an unsampled span.

### What was tricky

- The driver's tests make the handler of the log panic at the event of a statement. `report.end` sets `ended` before it logs, so the span must end in a deferred function that knows whether the log returned.

### What warrants review

- See step 3, which changed most of this after the review.

### Future work

None beyond step 3.

## Step 3: the review, and what it changed

**Author:** builder (otel-engine)

### Prompt Context

**Verbatim prompt:** (the requirements of step 1: "Review your own diff as your definition says")
**Interpretation:** have two reviewers go through the diff, fix what they agree on and what is serious, and run the checks and the long runs of the brief.
**Inferred intent:** land nothing that a later reader would have to fix.

### What I did

Two reviewers read `git diff main...HEAD` independently. Both found, and I fixed:

- **Literals reached the span through `error`.** SQLite's syntax errors quote a token: `select * from t where k = 'secret' 'tail'` gave the span `error` = `near "'tail'": syntax error`, and `select 'unterminated secret` gave `unrecognized token: "'unterminated secret"`, although `db.query.text` was absent there. The event has these only at Debug, beside the text. The span now leaves out `error`; a failure records it as the exception, as the spans of S3 do. A new subtest runs six texts with an argument and literals and searches every attribute, event, and status of the span for them.
- **The span of a transaction never ended when its commit or roll back panicked,** since `c.tx` is nil by then. `Conn.Commit`, `Conn.Rollback`, and `ending.end` now call `transaction.panicked` on a panic, which ends the span with `errTxPanicked` and the status Error, and logs no event, as before. A transaction whose log panicked had said "the statement panicked"; it says "the transaction panicked".
- **Weak tests:** the no-op tracer was treated as a real one without a test failing (now `e.tracer == nil` is checked, on a host whose `Wall` fails the test); the start of a span was untested (now a host whose monotonic clock ticks by a second at each reading and whose wall clock stands still pins it); the types of the attributes, the time and message of the exception, and a span that does not record (`sdktrace.NeverSample`) were untested; the laws of the text used `isLiteral` of the code under test (now a list of the test's own); no input crossed the cut of 1000 bytes (now the generator and the seeds do, and a case has an unreadable token after the cut).
- **Duplication and names:** `report.end` and `transaction.log` held the same two paths; one `Engine.emit` with a `unit` does it now, and a nil tracer is the engine without one, in place of a flag beside a no-op tracer. `queryText` beside the method `Conn.queryText` is `spanQueryText`; it gives nothing for a text without a token, which had given an empty attribute.
- **Comments:** the package comment said the context "hands to the storage core ... so that its commit is below it", which describes what is behind the `database` interface; it says the database now. Doc links for `token.Next` and `token.Illegal`; `Options.Tracer` says that the no-op tracer counts as none.

Kept, and why: the constants `spanStatement`, `spanTransaction`, and `maxQueryText` have one use each outside the tests, but the tests use each of them, as `eventStatement` is used. The span tests stay in `/internal/engine/trace_internal_test.go`, since the code that they test is in `trace.go` after the change. `TRUE` and `FALSE` stay in the text, which the semantic conventions would replace: the lexer reads them as names. A name in double quotes such as `"bob"` stays, as a name. The attributes of the semantic conventions are set at the end, so a sampler that decides at the start does not see them; the kind and the table are known only after the check of the text. A panic in the body of a loop over `Rows.All`, the caller's code, ends the query's span as a break does, by the rule that was there for its event.

The refactor added 2 allocations to each statement without a tracer (126 where there had been 124), the method values in the `unit`. `report.end` and `transaction.log` now log the event directly when there is no span, as before the spans, and the count is 124 again.

### Why

A span must never carry what the event keeps behind Debug, and a span that never ends is lost from the trace.

### What worked

- The reviewers ran their mutants through `go test -overlay`, without touching the worktree, and reported which survived; each survivor is now killed: dropping the anchor of the start (`wall := e.host.Wall()`) fails 2 subtests, and treating the no-op tracer as real fails 2.
- The long runs of the brief, on the final code, pass: `go test -count=1 -p 3 -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400` in 6 min 33 s, `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 60m ./internal/engine/` in 2 min 49 s, and `go test ./drivercheck/` in `/internal/sqlite/crosscheck` in 30 s. `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`, and `go test -count=1 ./internal/engine/ ./internal/sql/...` pass; `go test -count=1 .`, also with `-race`, fails only `TestOpen_realBucket`, for the missing credentials, as on `main`.
- A baseline of the engine before the spans, by putting the files of `main` in place for one run of `BenchmarkConn_trace` and restoring them: the same 124 allocations for a read and 390 for a write, and 48 bytes less for a read.

### What didn't work

- The first version of the new subtest put a bare word, `hunter2`, after a number and expected it to be gone from the span: it is a name to the lexer, and stays. The case was wrong.
- `go test ./internal/sql/mutation/` failed twice more on the renames: `FuzzSpanQueryText in trace_internal_test.go`, and `no such mutant: internal/engine/tx.go Conn.Rollback condition: t.writes == 1 => true`, since the body of `Conn.Rollback` moved to `Conn.rollback`. Both lists follow the code now, and the two equivalent mutants of the check of the level, once in `report.log` and in `transaction.log`, are one pair in `Engine.emit`.

### What I learned

- `equivalent.txt` keys mutants by function and by the order of equal mutants in it, so moving code between functions breaks the list, and `TestEquivalent` says which entry.

### What was tricky

- A deferred end of the span that runs on a panic of the attributes or the log must not build the attributes again if they were what panicked; `emit` builds them again only if they had been built.

### What warrants review

- The rule that the span leaves out `error` at every level, also for a failure's attribute, where the exception holds it: `/internal/engine/trace.go`, `unit.endSpan`.
- `transaction.panicked` and the `returned` guards in `/internal/engine/tx.go`.
- `/docs/todo/tracing.md` still says that the engine's tracer is unused and its spans not built; the other builder of tracing works on that file, so it is left to the merge.

### Future work

- The attributes `error.type` and `db.response.status_code` of the semantic conventions, if wanted.
