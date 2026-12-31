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

## Step 3. Check competing errors

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “Fix what matters, each with a test that fails first.”

**Interpretation** Check each reviewer's examples on an empty database before changing the parser.

**Inferred intent** Avoid giving the right words for an error SQLite would never reach.

### What I did

Claude Opus 5.6 and GPT-6.3 Astra reviewed 4e1e4f84 independently. I checked the order of reductions when a table or column constraint fails, when SQLite strips GENERATED ALWAYS from a type, and when a view or trigger checks the database name. The Split comparison now checks declaration errors from either side.

### Why

An invalid constraint can prevent a later check. A name lookup on the very token that triggers a window error can replace its message.

### What worked

The 205 combinations in TestCheck_competingActions and the 200,000 texts of TestCheck_declarations agreed on all the declaration errors. The hand checks passed 50 runs with the race detector. The merged core found the same two planted bugs at the same rates.

### What didn't work

Before the fixes, `go test -count=1 -run '^TestCheck_(actions|priorActions)$' ./internal/sql/stmt` gave `duplicate column name: a` for `create table t(a as (1) bogus, a)`. SQLite gave `error in generated column "a"`. The initial `go test -p 1 -count=1 -timeout 30m ./internal/sql/...` also failed TestCall_JudgeRefusal because a second primary key now gives SQLite's error.

### What I learned

The keys profile draws a refusal followed by a supported form. I replaced its second key with a named constraint, which is still refused. Only keys changed in TestNewSequence. In `S4QL_PROFILES=keys go test -count=1 -run '^TestDifferential$' ./internal/engine`, the 15 refusals moved to the new name. The required minima stay the same.

### What was tricky

A second primary key remains a parser test. An example in the list of unsupported forms would misstate the result, so I removed that example and used s4ql_notes for the reserved-name refusal.

### What warrants review

The parser handles six declaration errors. It can still encounter other errors that the grammar judge leaves undecided.

### Future work

Check the keys profile in CI with the other changes on the integration branch.

## Step 4. Pin the four engine errors

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “update the four stale assertions in internal/engine/keys_test.go and schema_test.go, comparing the new messages and codes with SQLite through the engine's pin helper, no change to the engine's implementation.”

**Interpretation** Check the same statements against the pinned SQLite and look through the driver examples.

**Inferred intent** Keep callers' expectations in sync with the front end.

### What I did

I moved the four assertions to pin and checked the driver tests and the dialect page for the old refusals. The driver now checks a second-key refusal where the first key names a missing column.

### Why

SQLite never reaches the second key in that example. The ordinary two-key case gives SQLite's own error.

### What worked

TestErrNotSupported accepted the replacement example. The driver had no stale expectations for the four statements.

### What didn't work

The old TestEngine_schemaRefusals expected `s4ql: not supported: PRAGMA (at offset 0)` for `pragma other.index_list(t)`. SQLite and the pass give `unknown database other`. TestDifferences also found three quotations lost from the documentation.

### What I learned

The tests use the quoted words to link each recorded difference to its explanation. I restored the decision on the empty schema and updated the quotation about unsupported forms.

### What was tricky

The first filter for hand tests included TestDifferential_plantedBugs. I interrupted the run and excluded that whole group.

### What warrants review

The four cases compare both codes, the message, and the offset through pin. For `pragma other.index_list(t)`, pin first reported `Expected "7", but got "-1"`. SQLite points at the database name. I carried its offset from the parser, including in later statements in Split. The 200,000-text search now checks offsets too and passed again.

The hand run also showed that TestPair_excuses used a duplicate column as a gap and TestEngine_renameNames expected CREATE and RENAME to reject sqlite_x the same way. TestKnownGap used to excuse a missed duplicate or unknown table option. I tightened that comparison and checked the remaining gap with a nonconstant default that stops SQLite before a later syntax error.

The lead approved both further test changes. TestPair_excuses pins the duplicate error against SQLite and still tests the excuse with the nonconstant default. TestEngine_renameNames checks CREATE against SQLite, then RENAME on SQLite with and without the source table. Only with the table does SQLite reach the reserved name. s4ql still refuses RENAME to that name. Both tests passed with `GOMAXPROCS=3 go test -p 1 -short -count=1 -run '^(TestPair_excuses|TestEngine_renameNames)$' ./internal/engine`.

The engine hand tests passed with `GOMAXPROCS=3 go test -p 1 -short -count=1 -timeout 20m -run '^Test' -skip '^(TestConn_differential|TestDifferential|TestSimulation)' ./internal/engine`. Lint found no issues.

### Future work

The lead runs premerge.

## Step 5. Replay the three premerge failures

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “the model should predict SQLite's error rather than excuse it.”

**Interpretation** Replay each failure on both heads and check the failing profiles at 400 sequences on their own shards.

**Inferred intent** Preserve the strength of the comparison.

### What I did

I read the failure excerpts of jobs 163416843236 and 163416843670 of premerge 52794683591. I ran `GOMAXPROCS=3 go test -p 1 -count=1 -run '^TestDifferential$' ./internal/engine -seed "$seed" -sequences 1` for 26080, 17038 and 15630. Each failed on c7992601 and passed on main at 95bd017fc.

### Why

Each Query starts with CREATE TABLE IF NOT EXISTS for a table that already exists. The populated SQLite accepted it. Preparing the same text on an empty database gave exactly what s4ql gave, before it could refuse a second statement.

### What worked

The model now prepares the first statement of a multi-statement Query on empty SQLite and compares the declaration error, both codes and the offset. The three replays passed. With GOMAXPROCS=3 and -p 1, TestDifferential at -sequences 400 passed mixed on 7/16 (2,000 sequences) and several on 13/16 (800).

### What didn't work

The engine gave `1/1: duplicate column name: window` for mixed-26080, `1/1: duplicate column name: cascade` for several-17038 and `1/1: duplicate column name: ovEr` for several-15630. The model expected `columns "", rows []`. Before the fix, `GOMAXPROCS=3 go test -p 1 -count=1 -short -run '^TestPair_queryDeclaration$' ./internal/engine` reproduced the mismatch with `1/1: duplicate column name: A`.

### What I learned

Exec can run the same first declaration on the live schema. The regression test exercises both paths.

### What was tricky

A successful prepare on the existing table hid the error in the first statement even though its text alone decides what Query gives.

### What warrants review

The test rejects success, refusal, a changed message, a wrong extended code and a wrong offset. It passed under -race -count=10. Lint passed. The engine and the accepted differences are unchanged.

### Future work

Merge main at 4d97fea4 and repeat the checks.

## Step 6. Merge the cursor and write changes

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “Merge origin/main with your fix of the three sequences, since premerge runs again on the merged tree anyway.”

**Interpretation** Bring 4d97fea4 into the branch with 9c020b58 and verify both areas the merge touched.

**Inferred intent** Give premerge the tree intended to land.

### What I did

I merged origin/main and adapted the fault insertIgnored to the new argument of touch. Only when the fault is planted does Insert read back the unchanged row.

### Why

The core holds row bytes now. Passing the proposed row could record a value the conflict kept out. Passing nil would mean a delete.

### What worked

With GOMAXPROCS=3 and go test -p 1 throughout, the three replays passed. I ran `S4QL_TEST_SHARD=7/16 S4QL_PROFILES=mixed go test -p 1 -count=1 -run '^TestDifferential$' -timeout 40m -v ./internal/engine -sequences 400` and the same for 13/16 and several. All 2,000 and 800 sequences passed. The two profiles compared 75,339 and 40,466 calls with SQLite and ran queries by cursor and loop.

### What didn't work

After a clean textual merge, `GOMAXPROCS=3 go test -p 1 -count=1 -short -run '^TestTx_Savepoint$' ./internal/core` gave `internal/core/tx.go:1072:68: not enough arguments in call to tx.touch`. Also, `main module (maragu.dev/s4ql) does not contain package maragu.dev/s4ql/internal/sqlite/crosscheck/drivercheck` when I ran TestReachedFiles from the root. Running it from internal/sqlite/crosscheck passed.

### What I learned

The same 974 and 851 seeds out of 1,000 detected the two Insert faults after the merge, and zero failed clean. I used `GOMAXPROCS=3 S4QL_SIM_SEEDS=1000 go test -p 1 -count=1 -parallel 2 -v -timeout 30m -run '^TestSimulation_plantedBugs$/.*insert' ./internal/core`.

### What was tricky

A merge without conflicts left a call with the old signature in the skipped-insert path.

### What warrants review

TestJobs and both TestReachedFiles passed with the existing costs and counts. The savepoint, insert, cursor, changed engine hand tests and equivalent mutant checks passed.

The driver's short tests passed. Lint of the changes in internal/core and internal/engine reported no issues.

### Future work

The lead reruns premerge on the merged tree.

## Step 7. Check the key of each snapshot row before sorting

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “Fix with the cause shown by a replayed seed; no floor is lowered and no symptom listed without it. Run every planted bug of the core at 1,000 seeds once on your final tree, since your model change touches them all.”

**Interpretation** Reproduce the failure of premerge 52804345930 and check the same seed with the fault removed and with its control.

**Inferred intent** Keep the simulation able to detect malformed snapshots without mistaking a panic for detection.

### What I did

Job 163450931295 failed on snapshotUnpinned. On cacb10a3, `GOMAXPROCS=3 S4QL_SIM_SEEDS=1000 go test -p 1 -count=1 -run '^TestSimulation_plantedBugs$/^should_find_a_snapshot_whose_every_table' -timeout 150m -v ./internal/core` reproduced `seed 217 panicked with the bug: [scheduler: task main panicked: a key of kind null`.

I replayed `GOMAXPROCS=3 go test -p 1 -count=1 -run '^TestSimulation$' -v ./internal/core -replay 217 -bug snapshotUnpinned`, then with -clean and -control separately. Both passed. In a diagnostic replay I compared the head, rows and log after the writes had ended.

### Why

The planted fault opens a fresh read transaction before each table. Commit 3 had a table whose key was columns 3 and 2. Commit 6 dropped it. After another create and drop, commit 18 created a table of the same name and width with key columns 1 and 2. Commit 19 held rows `1,-1,null` and `1,0,25`. The snapshot had commit 3's schema and those later rows. This workload does not enable Insert.

### What worked

The test decoder checks for NULL in each primary key column before comparing rows. In the replay, write 45 now reports `batch 0 has a row with NULL in primary key column "k1"`. The fault still produced the existing snapshot failure. The regression test, which puts the old schema over the later rows, passed ten runs under -race. The focused snapshot tests and lint passed too.

### What didn't work

Before the fix, `GOMAXPROCS=3 go test -p 1 -count=1 -short -run '^TestWriteSnapshot$/^should_detect_a_NULL' ./internal/core` failed with `Not true` and `<nil>`. The decoder had accepted the NULL.

### What I learned

The decoder's ordering check saw a zero for the NULL and accepted the two rows. The model's sort assumes a key has a value of its column's kind. A malformed key can reach that comparison in either position because the rows came from a map.

### What was tricky

A check of the width alone cannot distinguish the two tables. The regression test first verifies that the NULL is valid under the later schema.

### What warrants review

I ran `GOMAXPROCS=3 S4QL_SIM_SEEDS=1000 S4QL_TEST_SHARD="$shard/19" go test -p 1 -count=1 -run '^TestSimulation_plantedBugs$' -timeout 150m -v ./internal/core` for each shard in turn. The logs matched the 77 names in testdata/costs.tsv exactly once each, in 8,608 seconds in total. All 1,000 seeds detected snapshotUnpinned, 977 by a failed snapshot and 933 by a difference from the log, with overlap. No clean run or control found a violation. No floor or symptom changed.

### Future work

The lead reruns premerge.

## Step 8. Merge the replay suite

**Author** front-end-gaps

### Prompt Context

**Verbatim brief excerpt** “Merge origin/main (no conflicts expected), run that suite and the core's on the merged tree (one process, GOMAXPROCS=3)”

**Interpretation** Check the historical regressions and the individual seeds of the pinned examples after merging 9843f892.

**Inferred intent** Confirm that the front end still exercises the cases that caught earlier faults.

### What I did

I merged origin/main and ran `GOMAXPROCS=3 go test -p 1 -count=1 -v -run '^(TestSeedReplays|TestPinnedExamples|TestReplayDefaults|TestReachedFiles|TestJobs)$' ./internal/engine ./internal/core ./internal/testshard/shardtest`. From internal/sqlite/crosscheck I ran `GOMAXPROCS=3 go test -p 1 -count=1 -v -run '^(TestPinnedExamples|TestReachedFiles)$' ./drivercheck`.

### Why

The merge changed the simulation and the tests of generated statements on both sides.

### What worked

All 537 replays, 49 engine pins and 16 driver pins passed, as did TestReplayDefaults, TestJobs and both TestReachedFiles.

### What didn't work

No failures or skips.

### What I learned

The counts matched the replay branch. 352 records drew the original SQL, 107 drew different SQL, and 78 had no SQL digest. The 63 historical misses were already marked.

### What was tricky

A changed statement is logged even for a passing replay. The recorded digests distinguish those changes from a failure of a comparison.

### What warrants review

No replay record, pin, cost or floor needed a change.

### Future work

The lead runs premerge on the merged tree.
