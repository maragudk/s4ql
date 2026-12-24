# Diary: `in (select ...)`

Add `x in (select ...)` and `x not in (select ...)`, uncorrelated, to the conditions of `where`, `on`, and `having`, with SQLite's rows and errors. That it is built was decided on 2026-12-23, from [next-forms-2026-12-23.md](../research/next-forms-2026-12-23.md).

## Step 1: The requirements

**Author:** in-subquery builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-in-subquery/brief.md` and carry it out.

**Interpretation:** The subquery of `in` is any uncorrelated select of one column that runs as a scalar subquery or as a statement: with aggregates, `group by`, `distinct`, a join, or `order by` with `limit`, over the same table or another. It works in the `where` of `select`, `update`, and `delete`, in `on`, in `having`, and beside `and` and `or`. It runs once for each statement, before the rows of the statement, where a scalar subquery would run, so a write sees its table as it was. Its values go into a set that is charged to the budget of the statement. NULL, empty sets, and errors are SQLite's, and a comparison of two types is refused. A correlated subquery, `in (select ...)` as a value, a compound select, `in table`, and a row value stay refused, each with a rewrite that runs. The checks are hand-written tests, a search of several thousand statements against SQLite, a profile `insubquery` in slot 32 of every generated check, at least eight planted bugs, and an overlay test of the oracle itself.

**Inferred intent:** Let an application write the condition that 19 of 24 sampled applications use, 11 of them in a write, where no single statement can replace it.

### What I did

I read the agreements, the research, the statement pass, the engine's subqueries, joins, spools, and expressions, and the model of joins that the generated checks use.

### Why

The subquery can be any select that runs as a statement, so where its body is built decides how much of the engine is written twice.

### What worked

Reading how a query is built: every form that a statement supports, a join or a `distinct`, is already behind one function, `build.node`.

### What didn't work

Nothing failed here.

### What I learned

A list of `in` serves no lookup today, so a set has no rule of an access to take over.

### What was tricky

SQLite's order of errors differs between a select, which finds every table before any name, and an `update` or `delete`, which finds the table of a subquery when it reaches it.

### What warrants review

Nothing yet: no code changed.

### Future work

None from this step.
