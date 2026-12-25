# Diary: a CTE or subquery as a table of a join

A common table expression or a subquery in `from`, a *body*, runs only alone in `from` until now. This work makes it a table of a join.

## Step 1: The task

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-body-joins/brief.md and carry it out.
**Interpretation:** The brief asks for one or more bodies as tables of an inner, cross, or left join, on either side, with real tables and with each other: bodies that group, aggregate, use `distinct`, `limit` with a total order, `union`, and window functions, and a CTE read twice in one statement. It asks for a rule in the roadmap that says when a body is merged into the join and when it is computed once and joined as rows, for refusals whose advice runs, and for the same checks as the joins of #374 got: hand-written tests, a search against SQLite, a profile in slot 42, at least eight planted bugs, and overlays that check the oracle.
**Inferred intent:** `with x as (...) select ... from t join x on ...` is what applications write constantly, for a report per group joined back to its rows, and for the latest row per group joined to its parent. #401's search had 15,189 of 40,000 such joins answered with "run two statements". The refusal should become the exception, without a wrong row anywhere.

### What I did

I read the spec, the roadmap, `/docs/todo/cte.md`, `/docs/todo/joins.md`, the engine's `/internal/engine/body.go`, `/internal/engine/join.go`, `/internal/engine/operator.go`, and the statement pass, and measured SQLite 3.54.1 on when it computes a body of a join and when the error of one comes.

### Why

The rule for when a body is computed decides everything else: the order of the rows, the limit that they are charged to, and which error comes first.

### What worked

A small scratch shell over the vendored SQLite answered each question about order and errors with a statement.

### What didn't work

Nothing failed in this step.

### What I learned

SQLite computes the first body of a `from` as a coroutine, and each later one before the loop of the join, into a table with an automatic index. A CTE read twice is computed once. The error of such a body comes also where the outer table is empty, but not under `1 = 0` or `limit 0`. A `t.k` inside a body beside `t` is SQLite's own `no such column`.

### What was tricky

The names of a body come before those of the select around it, and the tables are looked up item by item in the order of `from`, with those of a body in the place of the body.

### What warrants review

Nothing yet.

### Future work

All of the brief.
