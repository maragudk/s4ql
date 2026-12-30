# The SQL front end on an empty database

## Step 1. Check what the text alone decides

**Author** front-end-gaps

### Prompt Context

**Verbatim prompt**

> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-front-end-gaps/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation** Check the early errors listed in /docs/todo/sql-front-end.md against SQLite 3.55.0 on an empty database. Give its errors before rejecting unsupported forms, check the byte limit before parsing, exercise Insert alongside Upsert in the core simulation, and try to break both parser judges.

**Inferred intent** Make the promises in /docs/spec.md observable to callers and independently testable.

### What I did

I traced the parser's pending errors, the statement checks, the oracle's setup retries, and the core model's comparison with the commit log.

### Why

A retry with an attached database can hide the first error on the empty database. The grammar still needs its separate test after setup.

### What worked

The core model already compares the net changes with the logged rows. The statement pass already has a separate length check.

### What didn't work

No runs yet.

### What I learned

SQLite can replace one message with another while processing a single token.

### What was tricky

A later syntax error on the same token wins, while an error on a subsequent token comes too late.

### What warrants review

Check both orders and the boundary between the empty schema and a lookup of a real table.

### Future work

Run 200,000 texts through both implementations and measure the two Insert faults over 1,000 seeds each.

## Step 2. Compare the first verdict and the committed changes

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “Run your own search: 200,000 generated texts through SQLite on an empty database and through s4ql; where SQLite gives one of these errors, s4ql must give the same code and message.”

**Interpretation** Match both codes and the message even if the grammar could read further.

**Inferred intent** Check the answer independently, including which of two errors wins.

### What I did

I recorded declaration checks at reductions in /internal/sql/parser, used them in /internal/sql/stmt, and added /internal/sql/oracle's empty-database verdict and a comparison in /internal/sql/parsetest. I exercised /internal/core's Insert in random savepoints and a simulation with upserts, first touches, and ignored conflicts.

### Why

The parser can lose the entire tree on a syntax error. Its token index still tells which checks ran before the fault. The model compares the resulting changes with the log, independently of how the core keeps keys.

### What worked

All six manual faults failed existing checks. In the oracle, treating syntax errors as accepted, successful prepares as undecided, or dropping offsets failed TestJudge. In parsetest, always agreeing or dropping the message or tail comparison failed TestRun_wrong. The six runs used `go test -count=1 -run '^(TestJudge|TestSchema_classify|TestCompare|TestRun_wrong|TestRun)$'` in the affected package. The 200,000 declaration cases agreed on 123,813 targeted errors and 75,221 grammar errors. The real byte boundary passed with `go test -tags s4ql_large_sql -count=1 -run '^TestCheck_(lengthLimit|large)$' ./internal/sql/stmt`.

### What didn't work

The sandbox first refused the Go build cache with `operation not permitted`. I reran with access to the cache. Before the changes, `go test -run '^TestCheck_actions$' ./internal/sql/stmt` gave `s4ql: not supported: schema name (at offset 13)` for a declaration in aux. The first large search found `SQLite gave 1/1 "missing datatype for ø.abort", got 1/1 "unknown table option: ø"`. The last option and the checks of STRICT run on the same token.

### What I learned

Before enabling the planted mutations, `go test -count=1 -short -run '^(TestSimulation|TestSimulation_plantedBugs)$/.*insert' ./internal/core` found neither in 200 seeds. With them on, 974 of 1,000 seeds caught a missing key and 851 caught an ignored one. Neither clean run failed. I used `S4QL_SIM_SEEDS=1000 go test -count=1 -parallel 2 -v -timeout 30m -run '^TestSimulation_plantedBugs$/.*insert' ./internal/core`.

### What was tricky

I replayed unexpected symptoms with `go test -count=1 -v -run '^TestSimulation$' ./internal/core -replay 750 -bug insertForgotten`, also with `-clean`. After inserting 17,-1, adding n2 failed with `the transaction deleted rows of the table, which the column has no value for`. Seed 46 deleted a row missing from the log and seed 11 read two such rows. With `-replay 4 -bug insertIgnored`, a transaction that changed nothing wrote a commit. These observations explain the accepted symptoms.

### What warrants review

Look for competing errors around the final option, the schema lookup of an otherwise supported declaration, and a declaration before another statement.

### Future work

Review the integrated branch and run the SQL packages, checks of the shards, and focused race tests.
