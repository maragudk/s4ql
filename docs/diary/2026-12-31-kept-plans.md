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
