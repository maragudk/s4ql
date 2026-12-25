# Diary: `insert ... select`

Markus decided on 2026-12-25 that `insert ... select` runs, with the query computed in full before the first row is inserted. This is the diary of the builder on the branch `insert-select`, from the brief of the lead.

## Step 1: The requirements

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/.../scratchpad/handoff-insert-select/brief.md and carry it out.
**Interpretation:** Build `insert into t [(columns)] select ...` through every layer, for any `select` that runs alone today, with `on conflict`, `returning`, and `with` where SQLite takes it, and check it as the last features were checked.
**Inferred intent:** The rewrite for a changed table, and 25 runtime statements in 9 of 24 sampled applications, should not carry rows through the application.

### What I did

I read the brief, the spec, the roadmap, and the records of the last features, and wrote the requirements down:

- **The rule.** The rows of the query are computed in full, from the state before the statement, and then inserted in the order in which the query gives them. The statement never reads its own writes, also with one table as source and target.
- **Forms.** Joins, groups, `distinct`, `order by` with `limit`, `union`, `with` before the `insert` and before the `select`, window functions, correlated subqueries, and parameters; `on conflict` and `returning`. `insert or ignore` and its like stay refused. A `select` without `where` before `on conflict` is SQLite's syntax error, and the message should say `where true`.
- **Limits, types, and constraints.** The computed rows are charged to the spool. A value of another type than its column is refused, with the `cast` named. A failure in one row rolls the statement back.
- **Checks.** Tests by hand against SQLite, a search of 3,000 statements, the profile `insertselect` in slot 47, at least eight planted bugs, the oracle checked by faults, and refusals whose advice runs.

### Why

The gap list of 2026-12-25 put the form among what stands between s4ql and real applications.

### What worked

Nothing to report yet.

### What didn't work

The brief names `docs/todo/insert-select.md`, which does not exist yet; this step creates it.

### What I learned

The form had been left out on 2026-12-23 because Markus was not sure that it is needed.

### What was tricky

Nothing yet.

### What warrants review

The rule, against the brief.

### Future work

The steps below.
