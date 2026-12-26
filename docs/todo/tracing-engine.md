# Tracing of the engine

The third piece of OpenTelemetry tracing: one span for each statement and one for each transaction that spans statements, in `internal/engine`. Built on 2026-11-29; the diary is `docs/diary/2026-11-29-tracing-engine.md`, and what holds for all of tracing is in [tracing.md](tracing.md).

## What is decided

Decided with Markus before the work started:

- **One span for each statement, also inside a transaction, and one for each transaction that spans statements.** Nothing finer: no span for a row, an expression, a subquery, or a lookup of an index.
- **The span of a statement carries its text with every literal replaced by `?`.** No argument and no value of a row is in any span.
- **The events stay as they are,** and are logged with the context that carries their span.

## Built

- **The span of a statement,** `s4ql.statement`, of the kind client, for each event `statement`: for `Conn.Exec`, `Conn.Query`, each statement of `Conn.ExecAll`, and the event of a text that fails before any of its statements runs. It is a child of the span of the caller's context, and the context that the statement hands to the core carries it, so that a commit and its requests to S3 are below it. It starts where the event's duration starts and ends where the event is logged; a query's ends when its rows end. A statement in a transaction keeps the parent that its own context gives it.
- **The span of a transaction,** `s4ql.transaction`, of the kind internal, for each event `transaction`: from `Conn.Begin` or `Conn.BeginReadOnly` to the end of `Conn.Commit` or `Conn.Rollback`, or to the end of the loop over the rows that the end waited for. It is a child of the span of the context of the begin, and starts only once the begin has succeeded, at the time the event's duration starts, so a begin that fails has no span, as it has no event. The engine runs the commit or the roll back with the span of the transaction in the context, whatever context it is given, so the driver's `Tx.Commit`, which has the context of the begin, commits under it too. A statement of its own runs in no transaction that spans statements, and its event says none, so it has no span of a transaction.
- **Times.** The events' durations are on the host's monotonic clock. A span starts at the host's wall clock minus the time that has passed on the monotonic clock since the event's start, and ends that start plus the event's duration, so the span's duration is the event's `duration.total` to the nanosecond.
- **Errors.** A span has the status Error, records the error, and has the text "statement failed" or "transaction failed" exactly when its event is at Warn or Error: the outcomes `core_error` (such as an unknown outcome of a commit, or a busy cache) and `internal_error` (a fault of s4ql, also a panic). Every other outcome leaves the status unset: `ok`, `sqlite_error` (such as a constraint or a syntax error), `not_supported`, `evaluation_error`, `tx_state`, `too_large`, `no_statement`, `wrong_arguments`, `lease_lost`, `refused`, and `canceled`, and a roll back that the caller asked for. If the handler of the log panics while it logs the event, the span still ends, with the outcome `internal_error`, the status Error, and the error of a statement or a transaction that panicked, and the panic goes on. So does the span of a transaction whose commit or roll back panics, which has no event, as before.
- **No tracer.** An engine whose tracer is nil or the no-op tracer of `go.opentelemetry.io/otel/trace/noop`, which the root package gives it without a provider, makes no span, reads no wall clock, and logs its events as before, with the caller's context. A tracer whose span does not record ends the span and does nothing else for it.
- **The driver.** The events `open`, `close`, `stop_seen`, and `panic` have no spans. A panic in the engine while a statement's span is open ends the span with the event, as `report.panicked` and the end of the rows did before, with the outcome `internal_error`. A panic in the body of a loop over `Rows.All`, which is the caller's code, ends the loop as a break does, so the query's event and span say `ok`; the driver's loop holds no code that panics there.
- **Cost.** `BenchmarkConn_trace` in `internal/engine` measures a read of one row by its key and a write of one row, each a statement of its own on the core with a store in memory. On the Mac Mini on 2026-11-29, three runs of 3 seconds each: without a tracer, a read took 20.0 to 20.1 µs, 8.2 KB, and 124 allocations, and a write 297 to 330 µs, 218.6 KB, and 390 allocations, as on the engine before the spans, which took 20.1 to 20.5 µs and the same allocations, and 48 bytes less for a read, the fields of the span in the report; with an SDK provider that records every span and exports none, a read took 22.8 to 23.8 µs, 13.0 KB, and 154 allocations, and a write 300 to 326 µs, 222.4 KB, and 421 allocations. The machine was busy with other runs, so the times of the writes spread; the allocations do not.

### The keys of the spans

The span has each attribute of its event under the event's key, but for these:

| Event | Span |
| --- | --- |
| `statement.sql` | none: `db.query.text` instead |
| `duration.total` | the span's start and end |
| `error` | the event `exception` of `span.RecordError`, only for a failure, which a refusal is not: a refused statement has `statement.refused` |

The span of a statement adds, from `go.opentelemetry.io/otel/semconv/v1.43.0`: `db.system.name`, `s4ql`; `db.operation.name`, the value of `statement.kind`, for a statement whose kind is known; `db.collection.name`, the value of `statement.table`, where it is not empty; and `db.query.text`, as below. The span of a transaction adds `db.system.name`. The span leaves out the error of an event at Debug, such as SQLite's, which is no failure: SQLite's syntax errors quote a token of the text, such as `near "'hunter2'": syntax error`, so the error can hold a literal, which the event has only at Debug, beside the text. `outcome`, `sqlite.code`, and `sqlite.extended_code` say what failed. The error of a failure, at Warn or Error, comes from the core or is a fault of s4ql, and holds no text of the statement.

### The text of a statement

`db.query.text` is made in `spanQueryText` from the tokens that `token.Next` reads, never from the raw text:

- A literal is a token of the kind `Integer`, `Float`, `QNumber`, `String`, or `Blob`, and becomes `?`. `NULL`, `TRUE`, `FALSE`, and `CURRENT_DATE`, `CURRENT_TIME`, and `CURRENT_TIMESTAMP` stay: they hold no value of the application's and say what the statement does, and the lexer reads `TRUE` and `FALSE` as names, which only the parser tells from a column. A parameter stays as it is written only when it is plain, and becomes `?` otherwise: see the follow-ups below.
- Spaces and comments are dropped, and one space stands between two tokens where either stood between them, so tokens that touch keep touching. The text is cut to 1000 bytes on the boundary of a character.
- A text that is not valid UTF-8, or that holds a NUL byte or a token that the lexer reads as `Illegal`, such as a string without its end, has no `db.query.text`, and nor has one without a token, such as one of only a comment.
- A name in double quotes stays, also one such as `"bob"` that the application meant as a string: the lexer reads it as a name, and s4ql refuses it as a column that does not exist.
- Each statement of `Conn.ExecAll` has the text of its own part. It is computed only when the span records.

Examples: `insert into t values (1, 'a''b', 1.5e3, x'0aff')` becomes `insert into t values (?, ?, ?, ?)`; `update t set c = -5 where k = +7` becomes `update t set c = -? where k = +?`; `select/* a 'secret' */c1 -- 42` and a newline and `from t1;` become `select c1 from t1;`; `select 'abc` has none.

`TestSpanQueryText` holds the cases, `TestHegel_spanQueryText` and `FuzzSpanQueryText` the laws: for a text that the lexer reads and that has a token, the result lexes again, holds no token that can hold data (a literal, or a parameter that is not plain), and has the tokens of the text that are not spaces or comments, in order, with `?` for each literal and each parameter that is not plain; for any other text, there is none.

## Follow-ups after the merge

Two follow-ups of 2026-11-29, and what the second found out; the diary is `docs/diary/2026-11-29-tracing-follow-ups.md`.

- **A parameter that is not plain becomes `?`.** SQLite's lexer, which `token.Next` follows, reads as one token of the kind `Variable` a `$`, `@`, `:`, or `#` followed by characters of a name (ASCII letters and digits, `_`, `$`, and every byte from 0x80 up), with `::` allowed inside, and a name followed by `(` and any text without a space up to `)`, in the style of Tcl. So `select $a(hunter2) from t` kept `$a(hunter2)` in `db.query.text`, and so did `$a::hunter2`, `#hunter2`, and `:a$hunter2`. `isPlainParameter` keeps a parameter only when it is `?`, `?` and digits, or `:`, `@`, or `$` and a name of ASCII letters, digits, and `_`; every other becomes `?`. A `?` that takes the place of a parameter cannot join the next token: what follows a parameter is never a digit that the result keeps, since a number after it becomes `?` too. The rule narrows the characters of a kept name and does not judge its content: `:hunter2` and `?4111111111111111` stay as written, as names of tables and columns do. The engine refuses every parameter but a bare `?` as not supported, so a named or numbered one is only ever in the span of a statement that fails.
- **The whole tree of spans, through the driver.** `TestOptions_TracerProvider` in the root package asserts the exact tree of the caller's trace, with the name, the kind, and `db.system.name`, `db.operation.name`, `db.collection.name`, and `db.query.text` of every span, for a read in autocommit, a write in autocommit, a write that checkpoints, an explicit transaction with two writes and a commit, and one with a write and a read that is rolled back, with each call of a transaction in a context of its own. Every span of that trace has ended, and none has a status. The database is opened and pinged under a span of the test, and only that span is in its trace, so no background work (`s4ql.lease`, `s4ql.watch`, `s4ql.catch_up`, `s4ql.settle`) takes the context of the open; at least one such span has started, and none is in the caller's trace. No name, attribute, event, or status of any span holds the marked value `hunter2`, which each statement in the caller's trace has as a literal and as an argument. The trees are as the design says, with no difference. Only `s4ql.watch` and the take of `s4ql.lease` start during these tests; a renewal, a catch-up, and a settling are covered by `TestSpans` in `internal/core`.
- **When a checkpoint runs.** After a commit or a catch-up, only when the log of the cache holds 1000 frames or more (`core.Options.checkpointAfter`, which the root package cannot set). A few small writes into a new cache never reach that, so four of the cases have no `s4ql.checkpoint`, deterministically; the third writes a blob of 5 MiB, 1280 pages of SQLite's default size, and has one below its commit. The rendered tree orders siblings by their lines, so it does not show that the checkpoint comes after the swap.
- **What the exact tree still depends on.** A request for the manifest to the fake store that took longer than the core's `StoreTimeout` of 5 seconds would end without an answer, and the commit would add spans to find out its outcome. The root package cannot set the timeout, and a request on the loopback to a store in memory takes well under a millisecond, so the test accepts it.

## What remains

- **Open: the attributes of the semantic conventions come at the end of a span, not at its start,** so a sampler that decides at the start does not see `db.operation.name`, `db.collection.name`, or `db.query.text`. The kind and the table are known only once the text is checked, after the span has started, and the text is computed only for a span that records.

- **Not built: the attributes `error.type` and `db.response.status_code` of the semantic conventions** for a statement that failed, which the brief did not ask for. `sqlite.code` and `sqlite.extended_code` carry SQLite's codes under the event's keys.
