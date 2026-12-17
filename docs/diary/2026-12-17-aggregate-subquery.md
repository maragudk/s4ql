# Diary: an aggregate as a scalar subquery

## Step 1: Check the scope of comparisons in WHERE

**Author:** aggregate-subquery builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-aggregate-subquery/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Allow one aggregate result column, including an expression over aggregates, wherever a scalar subquery can stand in the WHERE of a select, update, or delete. Check the result against SQLite and preserve the rules for ordinary subqueries.

**Inferred intent:** Let statements use an aggregate over the rows visible before the statement changes anything.

### What I did

I traced the comparison in `where (select count(*) from u) > 0` through /internal/sql/stmt/recognize.go and checked the existing refusal cases in /internal/sql/stmt/check_test.go.

### Why

The brief includes that example and limits the change to places where a scalar subquery can already stand. The two rules give different answers for this example.

### What worked

The two existing tests passed with access to Go's build cache. They pin the refusal on both sides of the comparison.

### What didn't work

`go test -count=1 -run '^TestCheck$/a_subquery_compared_with_a_literal|^TestCheck$/a_parameter_compared_with_a_subquery' -v ./internal/sql/stmt` first failed with `open /Users/maragubot/Library/Caches/go-build/4a/4aabef4b3233c09eda10cdd82f38a43af698761b5212fc7a410a03473d15e557-d: operation not permitted`. I reran it with escalated permissions.

### What I learned

The outer comparison needs a column or aggregate of its own. A scalar subquery is a value, even when it reads a column.

### What was tricky

Extending the inner select list alone leaves the outer comparison subject to the existing refusal of a value compared with a value.

### What warrants review

The lead needs to decide whether to extend the outer comparison as well. I stopped at this question as the brief requests.

### Future work

Implement the agreed scope and run the checks in the brief.

## Step 2: Run the aggregate over the inner rows

**Author:** aggregate-subquery builder

### Prompt Context

**Verbatim prompt:** Lead here. You are right, my example was wrong. Keep the existing rule: one side of a comparison needs a column of the outer statement, and value compared with a value stays refused, also with an aggregate subquery. Use where (select count(*) from u) > k in its place. Record comparisons between values, with that example, as an open item in docs/todo/aggregates.md. Carry on with the rest of the brief, and overwrite the report when you are done.

**Interpretation:** Extend the scalar subquery's result list, keep the comparison grammar, and verify SQLite's results and errors.

**Inferred intent:** A caller can use an aggregate to find rows or change them with the same guarantees as for other scalar subqueries.

### What I did

In /internal/sql/stmt/recognize.go I gave the inner SELECT its own aggregate scope and reused the aggregate select list for a single result expression. I extended the value checks in /internal/sql/stmt/stmt_test.go. Removing scalar count(*) from /internal/sql/stmt/stmttest/aggregates.go changed only the aggregates digest, from `7efd3e104913e261` to `fcc2d17048c8bf5a`. The near misses in /internal/sql/stmt/generate_test.go now try a plain scalar function.

In /internal/engine/subquery.go I put the existing aggregate and result projection above the inner filter. /internal/engine/results.go binds the result class before the scan, including the class of a parameter on each run. I added comparisons with SQLite in /internal/engine/aggregate_test.go and prepared and transactional calls in /conn_test.go.

### Why

An aggregate reads all its passing rows to produce one scalar. The outer comparison may use an index, even though its value comes from an expression without a column affinity. A typed minimum stays subject to the same comparison rules on an empty table.

### What worked

I compared 1,224 statements with the pinned SQLite in each setting of `reverse_unordered_selects`. The first 1,008 crossed twelve operand pairs, seven filters, six operators, and both sides of the comparison. The other 216 combined three outer lists with eight inner lists and nine conditions. The engine matched the values, column names, declared types, and errors. A subsequent probe of competing errors found cases the first search missed.

I used `go test -count=1 -overlay <fault>.json -run '^TestEngine_aggregateSubquery$' ./internal/engine` for three faults. Applying outer conditions to the inner rows gave k=0 instead of 1 and 2. Turning a NULL minimum into 0 returned row 0. Deleting the first row before computing the count changed the delete's affected count from 4 to 2. With `go test -count=1 -overlay stale.json -run '^TestAggregateSubquery$' .`, keeping the previous scalar gave 1 on the run expecting 2. No overlay applies to ordinary builds.

### What didn't work

`go test ./internal/sql/stmt -run 'TestCheck$/.*aggregate_subquery|TestCheck$/.*in_a_scalar_subquery'` first gave `s4ql: not supported: result column other than a column or * (at offset 34)`. After the parser change, `go test -count=1 ./internal/engine -run '^TestEngine_aggregateSubquery$'` gave `panic: engine: a subquery of a node of type *engine.Aggregate`. The new subquery builder takes that node apart too.

`go test ./internal/sql/stmt/... -run '^(TestCheck|FuzzCheck|TestProfile.*|TestAggregates)$'` caught `aggregates_internal_test.go:50: Not true` on an EXISTS before two outer aggregates. I had reset the outer WHERE flag when reading EXISTS. Each inner SELECT now saves and restores the outer scope. `go test ./internal/sql/stmt/stmttest -run '^TestNewSequence$'` reported `the digest of the profile aggregates is "fcc2d17048c8bf5a", and the test pins "7efd3e104913e261"`.

The first driver build gave `cannot use tx (variable of type *sql.Tx) as *sql.DB value in argument to exec`. I used `tx.ExecContext` directly. `make lint` reported unchecked return values of `p.Close` and `tx.Rollback`. Both deferred calls now handle the error.

### What I learned

Two independent scalar subqueries with the same text draw their own random bytes. With a counting source, the first minimum can match a row and the second can remove it. The test checks the result and the exact draw count on both engines.

### What was tricky

The OpenAI review pointed out that two misuses in separate subqueries can compete. A probe against pinned SQLite confirmed it for two misuses and for a misuse and a wide star on a write. I refused those combinations at the second subquery. The same probe showed that the inner misuse precedes RETURNING. A regression for a long bound argument gave `Expected "1/1: misuse of aggregate: count()", but got "18/18: string or blob too big"` before I moved the check ahead of binding. The first alias regression checked the SQLite offset field, which is 0 for refusals. It now checks the exact refusal message.

### Self-review

OpenAI, Claude Opus and Gemini found the competing errors and the earlier inner alias losing to a later outer one. OpenAI and Gemini also found the order of RETURNING and binding errors. After fixing them, I repeated the 1,224 statements and checked 520 cases of error order with and without a secondary index. The engine matched SQLite or refused the competing errors. Claude asked whether an outer misuse could lose to an inner one. All 648 combinations across three index configurations matched SQLite.

Claude and Gemini found a missing check of the outer column position. Gemini also found that an invalid aggregate plan could reach the scalar path without a result column. `go test -count=1 -run '^TestSubqueries$/should_panic' ./internal/engine` gave `Expected "engine: an aggregate subquery with 0 terms and 0 results", but got "<nil>"`. I split the test to check each count separately. The plan builder now checks both and accepts ORDER BY and LIMIT only on the ordinary path.

Build, vet, lint, the browser check, the SQLite driver cross-checks, and the package suite passed. The root package and the two S3 packages ran with `-short` because I had no bucket credentials. The new tests passed 50 runs under the race detector. Two five-minute runs of FuzzCheck passed with 17,551,402 and 18,313,480 executions. I updated the roadmap, the aggregate notes and the two package READMEs with the scope, the comparison rules and the order of errors.

### What warrants review

Read `subqueries.aggregateMisuse` alongside the order of checks in /internal/engine/operator.go and the alias precedence and length tests in /internal/engine/aggregate_test.go.

### Future work

The generated workload and planted simulation bugs for this step follow separately. The comparison with a literal stays open in /docs/todo/aggregates.md.
