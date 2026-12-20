# Diary: Generated checks for ordering by aggregates and grouping by expressions

## Step 1: Check which keys a statement can produce

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-step6-workload/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Draw aggregate sort keys and computed grouping terms from the aggregates profile. Compare each query with SQLite in the engine's input and output order, require measured coverage in all four checks, and try nine temporary faults.

**Inferred intent:** A broken group boundary, representative, or sort must change an observed answer even in a short generated run.

### What I did

I traced the type of a grouping term from binding through evaluation to `aggregate.sameGroup` in /internal/engine/operator.go. I checked the two numeric cases against the existing engine tests.

### Why

The brief asks each check to reach a group containing both integer `1` and real `1.0` and asks a generated comparison to catch a fault that separates them.

### What worked

With build cache access, `go test -count=1 -run '^(TestGroupNumericKeys|TestEngine_groupExpressionOrder)$' ./internal/engine/` passed. The first test supplies different numeric types directly to the group boundary and checks both input orders against SQLite. The second runs SQL with both signs of zero.

### What didn't work

The same command in the sandbox failed with `open /Users/maragubot/Library/Caches/go-build/3c/3c8e934fa045c9eb415bc2b711a121459d0e7294474fbcf0ea0c97ea58336d08-d: operation not permitted`.

### What I learned

As /internal/expr/README.md describes, binding fixes the non-NULL type of a grouping term for all rows. A parameter can change type between runs only.

### What was tricky

A query grouping by an integer term beside a real term compares integers with integers and reals with reals. It never tests the mixed comparison. Multiplying a signed value by `0.0` does give two representations in one term.

### What warrants review

The requested mixed-type floor cannot be reached through supported SQL. I asked the lead whether to keep that case at the operator boundary and use signed zero for the generated fault.

### Future work

The generator, oracle, floors, fault trials, and full validation await that scope decision.

## Step 2: Give SQLite the same input and tie order

**Author:** step6-workload

### Prompt Context

**Verbatim prompt:** Lead here. Yes to all three: show fault (d) with TestGroupNumericKeys at the operator boundary, leave the mixed integer and real floor out of the four SQL checks, and require both signs of zero in one group in those checks, with a planted split between them failing a comparison. Record in docs/todo/aggregates.md that the mixed case is unreachable from SQL while a bound grouping term has one non-NULL type, so that whoever adds a form that breaks that (case, coalesce, a typeless column) knows to add the kind. Carry on with the rest of the brief.

**Interpretation:** Check each reachable case through SQL and retain the operator test for mixed types.

**Inferred intent:** The required kinds should measure cases a query actually exercises.

### What I did

In /internal/sql/stmt/stmttest/groups.go and /internal/sql/stmt/stmttest/spool.go I separated the physical access from the final order. The new path puts an ordered subquery under the original projection and grouping clauses. It adds omitted terms to SQLite's order by the draw. Both harnesses check the whole ordered result.

### Why

Computing one rank at a time loses the connection between SQLite's sort expressions and its choice of representative. The old path still checks streamed column groups where an error can follow rows.

### What worked

The two TestPair_groups suites passed after I added the new forms, including scalar ranking, first-row reads, and deliberately wrong answers.

### What didn't work

`go test -count=1 -run '^TestPair_groups$' ./internal/engine/` first gave `no matching group order: [backward false: got access a scan of the index ix, in order` for `order by n desc` with a count alias. The first compilation of the new oracle gave `"strings" imported and not used`. I removed the import.

### What I learned

A computed grouping term uses the access of WHERE alone. An aggregate sort with column keys can still get a descending tie-breaker from an index on a forward draw.

### What was tricky

A bare tie-breaker can change which result SQLite computes again. Unary plus on each added term keeps the result list intact.

### What warrants review

The spooled forms use literals. Their grouping errors must come before any output.

### Future work

Draw the queries and measure their coverage and fault detection.
