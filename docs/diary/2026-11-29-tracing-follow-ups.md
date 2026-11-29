# Diary: follow-ups to the tracing of the engine

Two small follow-ups after the spans of S3 requests, the core, and the engine were merged (#195, #196, #197): a parameter's name could carry text of the statement into the span's `db.query.text`, and the root package's test of the option `TracerProvider` caught none of ten faults that a review put back into the engine's tracing.

## Step 1: replace parameters that are not plain, and assert the whole tree of spans

**Author:** builder (otel-tree)

### Prompt Context

**Verbatim prompt:**

> You make two small follow-ups to the OpenTelemetry tracing of the Go repository `maragudk/s4ql` (s4ql: a SQL database whose truth is a log of commit objects in S3, with a local SQLite cache, a storage core in `internal/core`, its own SQL engine in `internal/engine`, an S3 client in `internal/store/s3store`, and a `database/sql` driver as the only public API). Read `AGENTS.md` at the root first; its rules bind you. Use the skills `fabrik:go` before touching Go and `fabrik:diary` for the diary.
>
> **Setup.** You are in a worktree of your own. `git fetch origin`, `git reset --hard origin/main` (main holds #195, #196, #197: spans for S3 requests, the core, and the engine), `git branch -m otel-tree`. Scratch in `/Volumes/990/s4ql/otel-tree/` (set `GOTMPDIR` and `TMPDIR` to a `tmp` directory there; delete only that directory at the end). Diary: a new file `docs/diary/2026-11-29-tracing-follow-ups.md`. Notes: under a new heading in `docs/todo/tracing-engine.md`. Read `docs/todo/tracing.md`, `docs/todo/tracing-core.md`, and `docs/todo/tracing-engine.md` first. Another builder is adding tests to `internal/core` at the same time (branch `otel-core-tests`); do not touch `internal/core`.
>
> **1. A parameter's name can carry text of the statement into a span.** The attribute `db.query.text` of the span `s4ql.statement` is the statement's text with every literal replaced by `?` (`internal/engine/trace.go`, `isLiteral` and `spanQueryText`). Parameters are kept as written. SQLite's lexer, which s4ql's follows, reads Tcl-style variables as one token, so `select $a(hunter2) from t` keeps `$a(hunter2)` in the text. Fix: a parameter is kept as written only when it is `?`, `?` followed by digits, or one of `:`, `@`, `$` followed by a plain name (letters, digits, underscore); every other parameter token becomes `?`. Check how the lexer in `internal/sql` delimits such tokens (also the `::` form) and decide from that. Extend the table test, the Hegel property test, and the fuzz test (`TestSpanQueryText`, `TestHegel_spanQueryText`, `FuzzSpanQueryText`) so that they would have caught this: the property should say that no token of the result holds text from the statement other than keywords, identifiers, operators, and plain parameter names.
>
> **2. Assert the whole tree of spans through the public API.** The root package's test `TestOptions_TracerProvider` (`s4ql_test.go`) is weak: an independent review put ten faults back into the engine's tracing and this test caught none. Now that all three pieces are merged, make it (or tests beside it) assert the exact tree, with name, kind, and parent of every span, for: (a) a read in autocommit; (b) a write in autocommit; (c) an explicit transaction with two writes and a commit; (d) an explicit transaction that is rolled back. The expectation from the design: a read is the single span `s4ql.statement` under the caller's span; a write in autocommit is `s4ql.statement` → `s4ql.commit` → `s3.create` and `s3.swap` (and `s4ql.checkpoint` under the commit when one runs: find out when, and make the test deterministic about it); in an explicit transaction the statements are children of the span in their own call's context, `s4ql.transaction` is a child of the span in the begin's context, and the commit with its S3 requests is below `s4ql.transaction`. Background spans (`s4ql.lease`, `s4ql.watch`, `s4ql.catch_up`, `s4ql.settle` and their S3 requests) are roots of traces of their own and must never be in the caller's trace: assert that too, and assert on the caller's trace only, so that a renewal during the test cannot break it. If the real tree differs from this expectation, do not bend the test to it silently: report the difference. Also assert that no span's attributes, events, or status in these four cases hold a literal or an argument of the statements (use a marked value such as `hunter2` both as a literal and as an argument). Print the four trees (indented names, one line per span) in your report.
>
> **Rules.** Tests never skip except under `-short` and never depend on timing: run new tests with `-count=50` and under `-race`. Checks: `go build ./...`, `make lint`, `make check-browser`, `go test -count=1 . ./internal/engine/ ./internal/sql/...` (the root package needs `-skip realBucket` locally; never read or copy `.env`; run nothing against a real bucket). The change to `spanQueryText` only affects recording spans, so no long runs at the nightly's sizes and no mutation testing; if you rename or move a function, keep `internal/sql/mutation/equivalent.txt` in step, without adding entries. Commit messages in plain words through a single-quoted here-document (package-qualified identifiers in backticks, no attribution lines of any kind). Never use the word "eval" anywhere in a shell command, also not in quoted text. Do not touch `internal/core`, `site/`, `internal/simulator`, `README.md`, `docs/spec.md`, or other worktrees.
>
> **Landing.** Review your own diff, then push and open a pull request with `gh pr create --reviewer markuswustenberg` (plain words, bullet points, no "Summary" header, no test-plan or CI section). Merge `origin/main` if GitHub reports a conflict. Wait for the checks of your last push; count with `gh pr checks <n> --json bucket`; merge only with at least 29 checks, all in the bucket `pass` or `skipping`; an empty list means "not run yet"; no pipe between a check and the command that depends on it. Do not end your run while checks are pending. A failing check: read its log; fix it if your change caused it; rerun once only if clearly unrelated (say why). Merge with `gh pr merge <n> --merge`, confirm `MERGED` with `gh pr view <n> --json state`, delete the remote branch if GitHub did not.
>
> **Report** in at most 25 lines: the pull request and its merged state; the rule for parameters and examples before and after; the four trees as observed; any difference from the expected tree; anything you could not do.

**Interpretation:** close the leak of parameter text into `db.query.text`, make the tests of `spanQueryText` state a law that would have caught it, and replace the weak root-package test with one that pins the exact tree of the caller's trace in four (here five) situations, plus the separation of background work and the absence of a marked value.

**Inferred intent:** trust in what the spans show and in what they never show: no data of the application's in a span, and a tree that a fault in the parenting of any of the three pieces cannot change unnoticed.

### What I did

Read the lexer in `/internal/sql/token/token.go`. The cases `ccVarNum` and `ccDollar, ccVarAlpha` of `Next` give the forms: `?` and any digits; and `$`, `@`, `#`, or `:` followed by characters of `idChar` (ASCII letters and digits, `_`, `$`, every byte from 0x80 up), where `::` may appear inside, and where `(` after at least one such character starts a run of any bytes up to a space or `)`, kept in the token when it ends in `)`. So `$a(hunter2)`, `:b(x'00')`, `@c(--)`, `$a::hunter2`, `#hunter2`, `:a$hunter2`, and `$é` are each one token of the kind `Variable`.

Red first. Added cases to `TestSpanQueryText` in `/internal/engine/trace_internal_test.go`; changed the law of `TestHegel_spanQueryText` and `FuzzSpanQueryText` from "holds no literal" to "holds no token that can hold data" (`heldData`: a literal, an illegal token, or a `Variable` that the regular expression `plainParameter`, `^(\?[0-9]*|[:@$][A-Za-z0-9_]+)$`, does not match), and made `placeheld` put `?` in the place of such parameters too. Added Tcl and `::` pieces with `hunter2` to `drawSQL`, and two seeds to the fuzz test. All three failed as wanted: the table on the four new cases, the fuzz on its new seeds, and Hegel on `"$d::e"`, a piece that `drawSQL` had all along but whose law said nothing about parameters.

Then `isPlainParameter` in `/internal/engine/trace.go`, a loop over bytes independent of the test's regular expression, and the condition `isLiteral(kind) || kind == token.Variable && !isPlainParameter(...)` in `spanQueryText`. Green, and a fuzz run of 20 seconds (235,000 executions) found nothing.

For the tree: read `/internal/core/checkpoint.go` and `/internal/core/tx.go`. A checkpoint runs after a commit only when the log of the cache holds `checkpointAfter` frames, 1000 by default, which the root package cannot change; a few small writes into a new cache never get there. A commit sends its swap from the version that the instance knows, under the manifest lock that a renewal takes too, so a renewal cannot make the commit's swap fail and repeat against the fake store, which always answers. Rewrote `TestOptions_TracerProvider` in `/s4ql_test.go` with five subtests (the four of the brief, and a write of a 5 MiB blob that checkpoints), each rendering the caller's trace with `spanTree.render` (name, kind, and `db.query.text`, children sorted) and comparing it with the expected tree as a string, through `checkTrace`, which also checks that every span of the trace descends from the caller, that s4ql's spans have the scope `maragu.dev/s4ql`, that none has a status, that every started background span is in a trace whose root is background work and not in the caller's trace, that at least one started, and that no attribute, event, or status of any started span holds `hunter2`. Each statement holds `hunter2` as a literal and as an argument.

Checked that the new test catches faults by planting three by hand in the engine and reverting each: the commit of a transaction not run under the transaction's span (caught by the transaction case), a statement's context not carrying its span (caught by both write cases), and the raw text `statement.sql` copied to the span (caught by the `hunter2` check in every case).

Ran `go test -count=50` and `-race -count=50` of the new root test, `-race -count=100 -cpu 1,4` while the engine's tests ran beside it, `-race -count=50` of the tests of `spanQueryText`, `go build ./...`, `make lint`, `make check-browser`, and `go test -count=1 -skip realBucket . ./internal/engine/ ./internal/sql/...`: all pass.

### Why

The span's text is meant to say what a statement does without any data of the application's. A parameter in the form of Tcl, or one with `::`, is a place where the application writes free text into the statement, so it is data by the same reasoning as a literal. The root test is the only one that sees the three pieces together; asserting on counts of requests below a span let a commit move to the wrong parent unnoticed.

### What worked

Making the law say what must never appear (a token that can hold data) instead of what must appear: the Hegel test had drawn `$d::e` and `$f(g)` all along, and only the law was blind. Rendering the tree as a string makes a failure show the whole tree at once, and the expected trees in the test read as the design.

### What didn't work

`make lint` failed first with three findings of staticcheck:

```
internal/engine/trace.go:239:6: QF1001: could apply De Morgan's law (staticcheck)
s4ql_test.go:957:33: SA1019: (go.opentelemetry.io/otel/attribute.Value).Emit is deprecated: Use [Value.String] instead. (staticcheck)
```

The loop now uses a `switch` with an empty case for the allowed bytes, and the test uses `Value.String`. A fuzz command with `-test.fuzzcachedir` printed `ok maragu.dev/s4ql` and ran nothing that I could see; run from inside `/internal/engine` without that flag it fuzzed as expected. A first attempt to edit the test file through a Python here-document was refused by the worktree's guard as "too complex to verify"; edits went through the editor instead.

### What I learned

The engine's `TestReport_span` already covered most single-span properties, so the gap was only in the composition across the driver, the engine, the core, and the S3 client. The trees match the design exactly; nothing had to bend. The take of the lease at the start makes `s4ql.lease` and `s4ql.watch` spans before `PingContext` returns, so the check that background work exists is deterministic on started spans, not on ended ones.

### What was tricky

Keeping the tree deterministic without depending on time: the test only looks at the caller's trace, a checkpoint depends only on the number of frames, and siblings are sorted by their rendered lines, not by start time, whose clock resolution varies. The check of background spans walks parents through the started spans, since a renewal inside a settling can still be open when the test looks.

### What warrants review

`isPlainParameter` in `/internal/engine/trace.go` against the lexer's case `ccDollar, ccVarAlpha` in `/internal/sql/token/token.go`, and whether a `?` that replaces a parameter can join the next token (it cannot: what follows such a token is not a digit that the result keeps). In `/s4ql_test.go`, the five expected trees and `checkTrace`.

### Future work

None found beyond what the notes in `/docs/todo/tracing-engine.md` already list.

## Step 2: self-review with two competing reviewers, and what it changed

**Author:** builder (otel-tree)

### Prompt Context

**Verbatim prompt:** (the same brief as step 1: "Review your own diff, then push and open a pull request ...")
**Interpretation:** review the two commits of step 1 with the code-review skill, and address what holds up.
**Inferred intent:** land the change without the weak spots that a fresh reader finds.

### What I did

Ran the `fabrik:code-review` skill: two reviewers on `git diff origin/main...HEAD`. Neither found a fault in the production change; one checked all 3,368,420 texts of up to 5 characters over a 20-character alphabet against the laws, and idempotence. They agreed on these, which I fixed:

- **The background check could not fail.** `openTraced` opened with `t.Context()`, which carries no span, and every background span of these tests starts before the caller's span, so "not in the caller's trace" held by construction, and the walk to a background root was a tautology for spans started with `WithNewRoot`. `openTraced` now opens and pings under a span `open` of the test's tracer, and `checkTrace` asserts that only that span is in its trace: a lease task that kept the context of `Open` would put its spans there. The walk to the root is gone.
- **Spans that never end were invisible.** The tree came from `Ended()` only; it now also asserts that the caller's trace has as many started spans as ended ones.
- **Unreachable branches in `isPlainParameter`.** The lexer gives `?` only with digits, and every other first byte of a parameter only with more after it, so the check of digits after `?` and the length guard could never fail, and their mutants would survive. It is now "does not start with `#`, and every byte after the first is an ASCII letter, digit, or `_`", with the lexer's guarantee stated in its comment, and the table pins the boundaries `?0`, `?90`, `:azAZ09_`, and `@_`.
- **The public-API assertions of `db.system.name`, `db.operation.name`, and `db.collection.name` had been dropped.** `render` now writes those and `db.query.text`. A first try with every key that starts with `db.` failed on `db.prefix`, which the core puts on its spans, so the list is explicit.
- **The checkpoint case held no `hunter2`.** It now has one as a literal and one as an argument. A first try with `'hunter2' || ?` in `values` failed with `s4ql: not supported: binary operator (at offset 38)`, so the table got a fourth column.
- **Smaller ones.** The test spans are told apart by their scope `test`, not by the names `begin`, `first`, `second`; `backgroundSpans` became a list inside `checkTrace`; `execTraced` takes the context after `t`; the scan for `hunter2` covers span names; `[queryText]` in the comment of the Hegel test is `[spanQueryText]`; two ragged comments are rewrapped; `heldData` is an allow-list of kinds (keywords, names, operators and punctuation, spaces, comments, plain parameters), so a kind that nobody thought of fails it; and the engine's test of failing statements has `$a(hunter2)` and `:a::hunter2` too. The notes in `/docs/todo/tracing-engine.md` had "two" follow-ups over three bullets, "the fifth" for the third case, and no word of the catch-up's checkpoint; fixed.

Not changed: both reviewers noted that a plain name such as `:hunter2`, or `?` with many digits, still stays as written. The rule is the one of the brief and treats a parameter's name as it treats a column's; the engine refuses every parameter but a bare `?` anyway, so a named one is only in the span of a failing statement. Recorded in the notes, and left to the lead. Both also noted that the exact count of one `s3.swap` rests on a request to the fake store answering within the core's `StoreTimeout` of 5 seconds, which the root package cannot set; recorded and accepted. The comment of `token.Variable` in `/internal/sql/token/kind.go`, which lists only the plain forms, is outside the brief and left alone.

Then `go test -count=50`, `-race -count=100 -cpu 1,4` of the root test, `-race -count=50` of the engine's tests of the span text and of `TestReport_span`, a fuzz run of 20 seconds, `go build ./...`, `make lint`, `make check-browser`, and `go test -count=1 -skip realBucket . ./internal/engine/ ./internal/sql/...`: all pass.

### Why

A check that cannot fail is worse than none: it reads as coverage. The reviewers found exactly that in the part of the test that the brief cared about most, background work in the caller's trace.

### What worked

Two reviewers told to compete, with a narrow brief of what to look for: they converged on the same weak spots, and one ran an exhaustive check of short texts that no unit test would.

### What didn't work

The two first tries above: rendering every `db.` key (the core's `db.prefix` broke the trees), and `||` in `values` (refused as not supported). I did not plant the fault of a lease task that keeps the context of `Open` in `internal/core`, which the brief told me not to touch; the reasoning that the new check catches it is in the code, and one reviewer ran the variant under a span of its own and saw the background spans outside it.

### What I learned

The root test sees only `s4ql.watch` and the take of the lease as background work; renewals, catch-ups, and settlings need the core's synctest bubble to happen, so their separation from the caller's trace is the core's tests' to show.

### What was tricky

Telling which of the reviewers' design remarks were outside the brief: the rule for plain names is the brief's, so it stays and goes to the lead as a remark.

### What warrants review

`checkTrace` and `openTraced` in `/s4ql_test.go`, and `isPlainParameter` in `/internal/engine/trace.go`, which now relies on the lexer's shape of a `Variable` token.

### Future work

The comment of `token.Variable` in `/internal/sql/token/kind.go` could list the forms in the style of Tcl and with `::`, which it now leaves out.
