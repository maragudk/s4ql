# Diary: the log of a close, and stale documentation

A close that cuts off a request in the background logged a warning, and the package comment said that `-0.0` is stored. Both come from the hunt in `/docs/research/cross-feature-hunt-2026-12-31.md`.

## Step 1: Log what a close cuts off at Info, and correct the comments

**Author:** builder

### Prompt Context

**Verbatim prompt:**

> # Brief: two small findings of the hunt of 31 December
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/close-logs`, on the branch `close-logs`, new from `main` at 4f2e43f5. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/close-logs/` only. One test process at a time, with `GOMAXPROCS=4`. Read `AGENTS.md` first; its Memory section binds you (no test depends on timing or skips itself except under `-short`; nothing for state no writer produces). Use fabrik's `go`, `git`, `observability`, and `diary` skills.
>
> Read `docs/research/cross-feature-hunt-2026-12-31.md`: its two findings are your task.
>
> 1. **A normal `Close` that cuts off a snapshot being written logs `store_request` and `lease` at Warn,** where `Options.Logger`'s documentation promises Info for a normal close. Reproduce it in a test that forces the order of events (a store fake that holds the snapshot's write until `Close` is called; no sleeping), then make the levels what the documentation promises: a request cancelled by the instance's own close is not a warning, and a request that fails for another reason during a close still is. Check the same for every other background request that a close can cut off (the holder's writes, the lease's renewal, a download), and for the spans and metrics of those requests (a cancelled-by-close request should not count as an error there either, if the documentation of the telemetry says so; read `docs/todo/tracing*.md` and say what you found and did).
> 2. **The package comment in `s4ql.go` ("Statements") says that `-0.0` is stored;** since #467 a real column stores no negative zero (`ErrNegativeZero`), and a computed zero fails where the choice would show (`ErrOpenZero`). Correct it, and read the rest of the package comment and the exported symbols' comments against what `main` does now after the merges of 30 and 31 December (#458 total order, #462 returning in stated order, #465 access rules and `statement.reads`, #467, #470 `Options.SnapshotCommits`, #471, #475, #476 cursors): fix what is stale, add nothing new.
>
> Checks: your tests under `-race -count=50`; the hand tests of the root package and the core; `make lint`; `TestJobs`. No generated checks change, so none at size. Review with fabrik's `code-review` skill, two reviewers: Claude **on Opus** and codex **on `gpt-6.3-astra`** (plain correctness wording). When pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-close-logs/report.md`, first line `STATUS: question`, second line `ready for CI`, under 200 words: what logged at which level before and after, which other requests you checked, the stale comments you corrected, the review by family with model, commits. Then wait in your tab.

**Interpretation:** tell a request that the instance's own close cut off from one that failed, for the events and the spans of every background request, and make the public comments true of `main`.

**Inferred intent:** an operator who watches for warnings sees none from a normal close, and still sees a real failure that falls into one.

### What I did

The core now ends the contexts of its lease and snapshot tasks at a close with the cause `store.ErrCallerClosed` (`/internal/store/store.go`). The S3 client logs a request at Info when its error is that of a cancelled context with this cause and the store had not answered with an error (`request.cutOff` in `/internal/store/s3store/telemetry.go`). The core has one rule for its own units, `cutOff` in `/internal/core/core.go`, used by the renewal, the take, the release after a stop, the watch, the settling, the catch-up, and the snapshot. A span of a cut-off unit has the error as the attribute `error` and no status. s4ql has no metrics.

In `/s4ql.go` and `/errors.go` I corrected the sentence about `-0.0`, the list of values that match `ErrEvaluation`, and the causes for which an instance stops. The comment of an insert in `/internal/engine/engine.go` said that `-0.0` is stored, too. `/docs/todo/tracing.md`, `/docs/todo/tracing-core.md`, `/docs/todo/snapshots.md`, and `/internal/core/README.md` have the new rule.

### Why

Only the instance knows that it is closing, and only the client knows what happened to the request. A cause on the context carries the one to the other without a new parameter on `store.Store`.

### What worked

Tests whose store holds a request until the context ends need no sleeping, and were red at Warn for all four kinds of request before the change. Planting seven faults in the rule, one at a time, such as leaving out the cause or the check of the status, failed at least one test each.

### What didn't work

My first version lost the status of an error answer whose body the close broke off. `request.failed` leaves the status out when the error wraps the cause of the context, because a cause can hold a status of its own, and the new cause fell under that rule. The test that now covers it failed with `level=INFO ... http.status_code=0 ... https response error StatusCode: 503`. Both reviewers found it, and my own test, with a complete body, did not.

`go test .` without `-short` fails here on `TestOpen_realBucket`, with "AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are set neither in the environment nor in ... .env", as it must on a machine without credentials.

### What I learned

`net/http` fails the read of a body with the cause of the context, where a plain cancel gives `context.Canceled`. Giving a context a cause therefore changes error texts, from "context canceled" to "the end of the context, after the context ended: context canceled".

### What was tricky

The catch-up and the snapshot asked whether the instance is closing, and so hid a snapshot that the store refused during a close. They now ask about their error, as the other units do.

### What warrants review

`request.cutOff` and `cutOff`, and the tests at the end of `TestEvents`. Review by two: Claude on Opus, and codex on `gpt-6.3-astra`. Both found the lost status (fixed), the two rules for one thing (fixed), the incomplete causes of a stop (fixed), and this, which is left: when the store answers with an error at the very moment of the close, its request is at Warn and the renewal or the watch around it is at Info, because the client's error says that the context ended. The failure is in the log once, so I recorded it in `/docs/todo/tracing-core.md`. Codex alone found that the new test of the root package read the machine's AWS configuration (fixed), and that an answer of 200 without an `ETag` during a close is at Info (left, since no store that s4ql supports gives one).

### Future work

None.
