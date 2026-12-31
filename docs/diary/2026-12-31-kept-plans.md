# Diary: keeping the work of planning a statement with parts

## Step 1: the brief and the baseline

**Author:** kept-plans

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-kept-plans/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Keep the resolution and access of each select, including those of bodies, subqueries, compounds, and inserts. Keep successful expression checks by the types of arguments. Repeat everything that can depend on values in its original order.

**Inferred intent:** A repeated text should pay once for what its schema and argument types decide. No result, failure, or telemetry should change.

### What I did

I traced the builds of a query and a write from /internal/engine/kept.go through /internal/engine/operator.go, /internal/engine/body.go, and /internal/engine/subquery.go. I started a Linux profile at 7672bc7a for aggregates, ranges, and trails.

### Why

One resolution for every scan would let a subquery use the access of the surrounding query. A body can first run after the statement starts giving rows.

### What worked

The existing comparison of the definitions of tables and indexes covers rollback and readers with different schema versions. A checked program in /internal/expr/expr.go is already immutable.

### What didn't work

`ls bench/results/2026-12-31-e1e4bf7a-*` gave `zsh:1: no matches found: bench/results/2026-12-31-e1e4bf7a-*`. I measured the base commit instead.

### What I learned

The second use leaves a resolution. The third can take it. The length limit applies both to arguments and to literals, at different steps.

### What was tricky

A window points into the result list, and a distinct holds its items. A subquery of IN builds its rows during name resolution.

### What warrants review

Check the ownership of each value reachable from a kept select and the type of every parameter, including NULL, before using a checked expression.

### Future work

Run the generated comparisons, the planted bugs, a separate search of 300,000 statements against SQLite, and matching profiles after the change.

## Step 2: reuse each part, then compare the runs

**Author:** kept-plans

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-kept-plans/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Give every part its own resolution and checked programs. Compare the hot and cold paths and measure the work saved.

**Inferred intent:** A caller can change the schema, connection, transaction or arguments without noticing whether a statement has run before.

### What I did

- In /internal/engine/kept.go I gave each stage and level of the select and each subquery its own choice under the argument types of the statement. In /internal/engine/named.go I copied the mutable operators and redirected the references into those copies. In /internal/engine/telemetry.go I delayed publication until the statement ends so that it includes the choices of bodies that open late.
- In /internal/expr/expr.go I kept the successful type, sort and accepted length limit. /internal/engine/expression.go matches a program to the expression, table and grouping and replays its slots. Binding still gets the sets, clock, random source and actual arguments. A lower limit checks literals again. A correlated row with other types binds afresh.
- /internal/engine/kept_parts_test.go runs one deterministic text in eight by checksum over at least 80 calls of each profile, plus a parameterized probe in each. It compares with the cache disabled, also after changing arguments and the schema, in transactions on two connections, and after rollback. It reads stored rows of writes before rolling back.

### Why

A scalar subquery and a join choose access separately. An IN builds its source while resolving names. A saved type admits the next binding of that type, while evaluation can still fail, and its position among the other checks matters.

### What worked

All commands ran with `GOMAXPROCS=4`, one test process at a time.

- `go test -race -p 1 -count=50 -run '^TestEngine_kept$/should_(resolve|give_each)|^TestEngine_keptCorrelatedSets$|^TestBound_Checked$' ./internal/engine ./internal/expr` passed. The concurrent test mixes seven texts and index changes.
- `go test -p 1 -count=1 -short ./internal/engine ./internal/expr -skip '^(TestDifferential|TestConn_differential|TestSimulation|Fuzz)'` passed, as did `TestJobs`, `TestReachedFiles`, `TestSeedReplays`, and `TestPinnedExamples` without `-short`.
- `S4QL_PROFILES=cte,union,unionorder,windows,distinct,insertselect,subquery,insubquery,correlated,bodyjoins,bodychains,nested,bodyanswers,orderedsums,aggregates,access,uniqueorder,transactions,params,valuesexprs,returningexprs,joins,joins3,arithmetic,selectlist,computed,limittext go test -timeout 20m -count=1 -run '^(TestDifferential|TestConn_differential|TestSimulation)$' ./internal/engine` passed.
- `S4QL_ENGINE_SIM_SEEDS=1000 go test -timeout 20m -v -count=1 -run '^TestEngine_kept(Parts|State)_plantedBugs$' ./internal/engine` found all the faults. /internal/engine/README.md gives each rate. Both controls were clean.
- A scratch overlay compared 300,000 statements of twelve forms with SQLite, with different arguments and alternating connections. Each ran three times, and one in 32 ran again after an ALTER or CREATE INDEX inside a transaction. The first search gave each statement a separate comment. I repeated it varying predicates, expressions and ordering. Both runs agreed with SQLite in 909,375 executions each, with a resolution ready before all 300,000 third runs.

### What didn't work

- `GOMAXPROCS=4 go test ./internal/engine -run '^TestEngine_kept$/should_resolve' -count=1` first gave `open /Users/maragubot/Library/Caches/go-build/10/106df03017dfcbfb332c66608eccd792251e9f0d41aac80b650349f377394f04-d: operation not permitted`. With access to the build cache it gave `Expected "1", but got "0" (type uint64)` for the first subquery. During implementation I got `internal/engine/operator_internal_test.go:1637:65: not enough arguments in call to u.bind`, then `panic: runtime error: invalid memory address or nil pointer dereference` in the empty reader for CheckTexts, then `3 values for 0 columns` on repeating an insert with no explicit target list. I passed the run, added the reader operations and excluded the implicit list from the explicit width check.
- `GOMAXPROCS=4 go test -count=1 -v -run '^TestEngine_keptProfiles$' ./internal/engine` found `s4ql: internal error: the storage core refused a call that the engine had checked: invalid: invalid read of a row table`. The held inner table needs the lookup columns in addition to the probes. The same test first used a comment to force a fresh text. SQLite can include it in the name of the last result column, so the control now runs exactly the same text.
- `GOMAXPROCS=4 go test -count=1 -run '^TestEngine_keptCorrelatedSets$' ./internal/engine` gave `Expected "0", but got "1" (type int)` after row 1 of run 2. I cleared the statement cleanup list before the template path returns. The test passed.
- `GOMAXPROCS=4 make lint` gave `QF1001: could apply De Morgan's law (staticcheck)`. A switch now distinguishes the two broader faults from the trials for the narrower ones. Lint and the 1,000-seed trials passed again.
- `GOMAXPROCS=4 go test -p 1 -count=1 . ./internal/sql/mutation` passed the mutation package. `TestOpen_realBucket` gave `s3test: the tests against a real bucket cannot run: AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY are set neither in the environment nor in /Users/maragubot/Developer/s4ql/.claude/worktrees/kept-plans/.env; run go test with -short to skip these tests, and see the documentation of internal/store/s3test`. The Makefile uses `-short` for local tests without credentials. `GOMAXPROCS=4 go test -short -p 1 -count=1 . ./internal/sql/mutation` passed.
- The first profile after implementation showed one extra object and roughly 2 KiB more per plain lookup. `go tool pprof -top -alloc_space -tagfocus 'run=s4ql ranges/by-song' ranges-allocs.pprof` attributed 400 KiB over 200 operations to each of buildQuery and selectAgain. Both captured the entire build in a method value. In 5a83cdfd I moved the method to the subqueries and installed it only when the select has any. The subquery, correlated, kept, replay, and pinned tests and lint passed again.

### What I learned

The named suite operations already kept their access on the base commit. I also ran a scratch copy of the range workload with eight queries with parts to measure those directly. The machine was busy, so I used counts and CPU shares only.

I used `GOMAXPROCS=4 make bench-profile PROFILEWORKLOADS=aggregates,ranges,trails PROFILEOUT="$out" PROFILEFLAGS='-kinds cpu,allocs'` at 7672bc7a8 and 5a83cdfd. The scratch workloads used the same command with `PROFILEWORKLOADS=ranges`, changing only the eight reads and their names in copies of /bench/ranges.go. Each got the same arguments and database at both commits. The CTE adds one to the microphone number, the DISTINCT lists microphones, the compound unites two nights, and the subquery in FROM limits the inner order by night and number. IN compares recording numbers, the window numbers rows, the scalar select reads the latest night, and EXISTS checks both columns of the key.

The columns give Go objects and bytes per operation, then CPU percentages for name resolution, access choice, and expression checks in that order. A dot means no sample. I used `go run ./cmd/profile share` from /bench with `'resolve=^engine\.(build\.named|newResultList|.*\.resolved|resolved[A-Z].*|.*\.names|.*\.scope)

A program cannot keep the values of an IN, and the set of a correlated IN closes at the end of a row. A join that reads a held body opens a reader for exactly its lookup columns.

### What warrants review

Claude Opus 5.6 and OpenAI gpt-6.3-astra both reviewed 081e33dd and found the retained sets. The Codex review prompted the comparison of stored rows. I clarified the ownership comments from the Opus review. The existing 128 KiB limit still drops an entire resolution if adding another choice makes it too large.

### Future work

The lead runs CI and premerge on the branch that will land. No floors, symptoms or time limits changed.
 'choose=^engine\.(chooseAccess|.*\.planLookup)

A program cannot keep the values of an IN, and the set of a correlated IN closes at the end of a row. A join that reads a held body opens a reader for exactly its lookup columns.

### What warrants review

Claude Opus 5.6 and OpenAI gpt-6.3-astra both reviewed 081e33dd and found the retained sets. The Codex review prompted the comparison of stored rows. I clarified the ownership comments from the Opus review. The existing 128 KiB limit still drops an entire resolution if adding another choice makes it too large.

### Future work

The lead runs CI and premerge on the branch that will land. No floors, symptoms or time limits changed.
 'check=^expr\.(Check|CheckGrouped|.*\.typeOf)

A program cannot keep the values of an IN, and the set of a correlated IN closes at the end of a row. A join that reads a held body opens a reader for exactly its lookup columns.

### What warrants review

Claude Opus 5.6 and OpenAI gpt-6.3-astra both reviewed 081e33dd and found the retained sets. The Codex review prompted the comparison of stored rows. I clarified the ownership comments from the Opus review. The existing 128 KiB limit still drops an entire resolution if adding another choice makes it too large.

### Future work

The lead runs CI and premerge on the branch that will land. No floors, symptoms or time limits changed.
`.

| Operation | Objects before | After | Bytes before | After | CPU before | After |
| --- | ---: | ---: | ---: | ---: | --- | --- |
| CTE | 643.0 | 321.4 | 189359 | 78822 | 28.8 / 2.4 / 0.9 | 0.5 / . / . |
| DISTINCT | 3491.8 | 3389.8 | 145942 | 126022 | 1.0 / 0.3 / . | . / . / . |
| UNION | 4226.3 | 3664.4 | 400390 | 203061 | 4.3 / 1.0 / . | . / . / . |
| FROM | 909.9 | 502.9 | 188508 | 57516 | 25.6 / 0.4 / . | . / . / . |
| IN | 622.7 | 472.2 | 64270 | 40183 | 50.0 / . / . | . / . / . |
| Window | 3643.5 | 3553.5 | 185786 | 166971 | 2.2 / 1.2 / . | . / . / . |
| Scalar | 207.0 | 146.0 | 29912 | 16744 | 11.1 / 7.4 / . | . / . / . |
| EXISTS | 612.8 | 176.8 | 79821 | 28495 | 52.8 / 2.5 / . | . / . / . |
| totals | 4521.1 | 4520.1 | 270092 | 268091 | . / . / . | . / . / . |
| fullest-days | 2098.8 | 2093.8 | 136075 | 132796 | . / . / 0.7 | . / . / . |
| faint | 1161.5 | 1160.5 | 65926 | 63927 | . / . / . | . / . / . |
| by-song | 98.8 | 97.8 | 11653 | 9653 | . / . / . | . / . / . |
| open-faults | 2273.5 | 2272.5 | 163130 | 161131 | . / . / . | . / . / . |

### What was tricky

A program cannot keep the values of an IN, and the set of a correlated IN closes at the end of a row. A join that reads a held body opens a reader for exactly its lookup columns.

### What warrants review

Claude Opus 5.6 and OpenAI gpt-6.3-astra both reviewed 081e33dd and found the retained sets. The Codex review prompted the comparison of stored rows. I clarified the ownership comments from the Opus review. The existing 128 KiB limit still drops an entire resolution if adding another choice makes it too large.

### Future work

The lead runs CI and premerge on the branch that will land. No floors, symptoms or time limits changed.

## Step 3: merge the group cursors

**Author:** kept-plans

### Prompt Context

**Verbatim prompt:** “Lead here. group-cursor (#472) has landed on main, with lower-sizes (#474) before it. Merge origin/main at your next clean point; nothing else changes for you.”

**Interpretation:** Merge the landed cursor work before handing off the branch.

**Inferred intent:** Check reuse with the new operators while keeping the measurements of the two changes separate.

### What I did

`git fetch origin main && git merge --no-edit origin/main` merged b5f7061cb as 3f766fda3. I checked the merged changes to /internal/engine/operator.go, /internal/engine/results.go and /internal/engine/spool.go and read the profiles of e1e4bf7a that arrived with the merge.

### Why

The cursor now holds a group while a caller is reading its rows. Its inputs still have to belong to that run.

### What worked

The merge needed no conflict resolution. The cursor, grouping, DISTINCT, kept statement, replay, pinned, shard and reached-file tests passed on the merge. I reran the differential, transaction and simulation checks at CI size for `aggregates,distinct,countdistinct,bodyjoins,cte,orderedsums`, then `make lint` and `go test -short -p 1 -count=1 . ./internal/sql/mutation`, all with `GOMAXPROCS=4`.

### What didn't work

No new failure on the merge. The root package's real bucket still needs CI credentials.

### What I learned

The named suite operations have different baselines after the cursor work. Step 2 compares two revisions on the same base.

### What was tricky

The operator files changed on both branches. The merge kept the new cursor code and the copies of the input lists.

### What warrants review

CI and premerge on the combined tree.

### Future work

Replay any failing jobs from the lead before merging.
