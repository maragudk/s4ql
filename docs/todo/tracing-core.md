# Tracing of the storage core

The second step of the piece of work OpenTelemetry tracing, whose decisions are in [tracing.md](tracing.md): the spans of the storage core, on `core.Options.Tracer`. Built on 2026-11-29; the diary is `docs/diary/2026-11-29-tracing-core.md`.

## What is decided

Decided with Markus before the step started:

- **One span for each unit of work that has an event,** and nothing finer: a commit, a change of the lease, a catch-up, a checkpoint. The phases of a commit stay attributes of its span. Nothing for each row or change.
- **All background work is traced,** each renewal, watch, catch-up, take, and release in a trace of its own, with its requests to S3 as children.
- **The events stay as they are,** and are logged with the context of their span. No metrics, no `otelslog`.

Decided by Markus after the step was built, on 2026-11-29:

- **Watches keep their spans, also those that find nothing new.** All background work is traced, watches included. A spare instance so makes one root span `s4ql.watch` each `Options.Watch`, 5 seconds by default, and one for its request; a sampler of the application can drop them by their name without losing a take.

## Built in this step

### The spans

All are of the kind internal, and carry `db.prefix` and `instance.id` from their start.

| Span | Unit | Parent |
| --- | --- | --- |
| `s4ql.commit` | `Tx.Commit`, from its stopwatch to its event `commit` | the caller's span |
| `s4ql.checkpoint` | a checkpoint that runs, to its event `checkpoint` | the commit or the catch-up |
| `s4ql.lease` | a take, a renewal, or a release, to its event `lease` | root, but a renewal inside a settling or a catch-up is its child, and the release of `DB.Close` is a child of the span of Close |
| `s4ql.catch_up` | a catch-up that has something to apply, to its event `catch_up` | root |
| `s4ql.watch` | a read of the manifest by an instance that does not hold the lease, before it waits or takes the lease | root |
| `s4ql.settle` | the read of the manifest that settles the swaps whose outcome is unknown, and the renewal that it may send | root |

`s4ql.watch` and `s4ql.settle` are the two spans without an event, added so that every request of the lease task is in a span. A take's event counts its `duration.total` from before the read of the manifest, so the take's span starts at the same moment as the watch that read it, in a trace of its own beside the watch's, with only the swap (or the create) as its child. A sampler that decides by the name at the start can so drop the watches and keep the takes.

The lease task gets the context of `core.Open` without its cancellation and without its span (`trace.ContextWithSpanContext` with an empty span context), also when the instance has no tracer, so an application's handler never sees the span of Open on an event of the task. That alone makes every unit of the task that is not inside another a root; the watch, the take, the settling, and the release after a stop also pass `trace.WithNewRoot`, as agreed, which changes nothing beside it. A renewal and a catch-up are roots by their context, because a renewal also runs inside a settling or a catch-up, and is then their child. A checkpoint during a catch-up is the catch-up's child.

A span starts at the host's wall clock at the start of the unit's stopwatch and ends that much later as the monotonic clock of the host measured, so its duration is the event's `duration.total` exactly. Without a tracer (the no-op tracer of `go.opentelemetry.io/otel/trace/noop`, which is what a nil provider becomes), the core reads no wall clock for a span and starts none; the simulation, which runs without one, keeps its traces. Another tracer that records nothing, such as one with a sampler that samples nothing, costs a wall clock reading and a context for each unit.

### The keys

A span takes the attributes of its event under the same keys. Two exceptions: `duration.total` is not copied, and every other duration is a float64 of milliseconds under the event's key with the suffix `_ms`: `duration.spool_ms`, `duration.upload_ms`, `duration.swap_ms`, `duration.cache_ms` of a commit, `duration.walk_ms` of a catch-up, and `lease.duration_ms` of a take. The error of a failed unit goes to `RecordError` (the span event `exception`), not to an attribute; a unit that is not a failure and has an error, such as a catch-up that a close ended, carries it as the attribute `error`. No key of the semantic conventions fits exactly: the core has no request, no database system of the conventions' list, and no operation that `db.*` describes, so it uses none.

A catch-up also carries `catch_up.commits`, what it applied, `commit.bytes`, the bytes that it read to apply them, those of a try that failed too, `catch_up.downloads`, the downloads that it began, also those that failed, and `catch_up.spooled_bytes`, the most bytes that it kept from the walk (2026-12-25). More downloads than commits mean that a download failed, that the cache was busy, that the log did not fit `Options.CatchUpSpoolLimit`, or one of the next two. `catch_up.disk_full` is true if the disk was full for the spool, which then held nothing. `catch_up.damaged` counts the commit objects that the disk gave back with other bytes than were written: more than 0 is a reason to look at the disk, which holds the cache too.

The spans without an event carry:

- `s4ql.watch`: `outcome` (`waiting` for the holder's lease to time out, `taking` when a take follows, or `failed` when the read failed) and `lease.holder`, the holder that the manifest names, empty if none.
- `s4ql.settle`: `outcome`, which is what the read found: `unchanged`, `landed`, `lost`, or `failed`.
- `s4ql.lease` of a take that sent its swap but has no event: `lease.transition` `taken`, `lease.previous_holder`, and `outcome` `refused` (the store refused it) or `unknown` (no answer).
- `s4ql.lease` of a release by Close that found the manifest not naming this instance: `lease.transition` `released`, `outcome` `not_holder`, `attempts`.

Two events without a duration put their facts on the span of the unit they happen in, as attributes, with no span events:

- The loss of the lease (`lease` with `lease.transition` `lost`): `lease.transition` and `lease.holder`, on the renewal, the commit, or the settling that found it. A renewal that finds the loss has no event of its own, so its span is the loss: `lease.transition` `lost`, `outcome` `lost`, `lease.holder`.
- The settling of an unknown outcome (`unknown_outcome`): `unknown.kind`, `unknown.outcome`, `unknown.attempts`, `unknown.duration_ms`, and `commit.name` for a commit, on the renewal or the settling. The keys of the outcome, the attempts, and the duration have the prefix `unknown.` because the renewal has its own.

A refusal, "busy", a stop, and the end of a transaction for the lease add nothing: the error of the unit they happen in already says it.

### Which outcomes are errors

A span has the status Error, with the text "<unit> failed" (`commit failed`, `lease failed`, `catch_up failed`, `checkpoint failed`, `watch failed`, `settle failed`) and the error recorded, exactly when its event is at Warn or Error. For the spans without an event, by the same reading, with one rule from the catch-up: a request that a close of the instance cut off is no failure, so a watch, a take, or a settling that a close ended has `failed` or `unknown` as its outcome, its error as the attribute `error`, and no status. Since 2027-01-01 this holds for the units with an event too: a renewal, and the one try of a stopped instance to release the lease, whose request a close cut off are at Info. The unit asks whether its error is that of the end of its context by the close (`cutOff` in `core.go`), and not whether the instance is closing, so a unit whose request had failed for another reason before the close ended its context stays a failure. A request that the store answers with an error at the moment of the close has an error that says that the context ended, so its own event is at Warn and its unit is not. A catch-up and a snapshot follow the same rule.

| Unit | Error | Not an error |
| --- | --- | --- |
| commit | `not_committed` (also a commit refused for lack of the lease), `unknown`, `committed_and_stopped` | `committed`, `empty` |
| take | `failed`, `unknown` | `taken`, `refused` |
| renewal | `failed`, `unknown`, `conflict` | `renewed`, `lost`, `unknown` when a close cut its request off |
| release | `failed` | `released`, `not_holder`, `failed` when a close cut it off, which then releases the lease itself |
| catch-up | `failed`, but not when a close ended it or the cache moved | `caught_up` |
| checkpoint | `failed` | `checkpointed`, `held_back`, `busy`, `locked` |
| watch | `failed` | `waiting`, `taking` |
| settle | `failed` | `unchanged`, `landed`, `lost` |

`committed_and_stopped` has no error to record, so its span has the status alone.

### The tests

`TestSpans` in `internal/core/telemetry_test.go` runs in a bubble of `testing/synctest`, with an SDK provider of its own (`s3test.Trace`) and a store wrapper that starts a span for each request. It checks each unit above for its parent, attributes, and status, through the outcomes that the scenario tests can produce; that every span of an event agrees with it, key by key and in its duration; that every request to the store is a child of a span of the core; that no span of the lease task is in the trace of the span in the context of `Open`; and that an instance without a tracer makes no span, and logs each event of the lease task with no span in its context.

## The tests of the outcomes

A step after the review of the spans, on 2026-11-29; the diary is `docs/diary/2026-11-29-tracing-core-tests.md`.

- **Every outcome in the table above has a test now**, as subtests of `TestSpans`, each with its name, outcome, status, and parent or root: a take with no answer and one that a close cuts off, a take refused, a renewal in conflict, a release that fails in the lease task and in Close, the release of Close that finds no lease of its own (`not_holder`), a catch-up that a close ends and one that ends for the lost lease, a checkpoint that fails, is held back, or is locked, a settling that fails, finds the swap landed, or finds the lease lost, and the loss of the lease that a commit finds. `TestDB_checkpoint_busy` checks the span of a busy checkpoint, since only cgo can make one. For each of these outcomes, a test fails when the call that ends or marks its span is removed.
- **The stop after a failed checkpoint** is logged with the context of the unit that checkpoints, the commit or the catch-up, and no longer with that of the checkpoint's span, which had ended. Its name, attributes, level, and place among the events are as before.
- **The level of a failed unit without an event** (`stopwatch.failedLevel`) looks at the stop of the instance only for a span that records, so an instance without a tracer takes no lock for it.

## What remains

- **Built: the spans of the engine,** a statement and a transaction, in `internal/engine/trace.go`; see [tracing-engine.md](tracing-engine.md).
- **Known: a step of the wall clock during a unit.** A span of the core ends at its start by the host's wall clock plus what the monotonic clock measured, so that it agrees with its event; the spans of the requests to S3 end at `time.Now()`. A step of the wall clock during a unit can put a request's span outside its parent's.
