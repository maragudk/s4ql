# Diary: expressions in `returning`

Let `returning` of an `insert`, an `update`, and a `delete` take what the select list of a one-table `select` takes: expressions, aliases, `*` beside other columns, and qualified columns.

## Step 1: The requirements

**Author:** returning-exprs builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-exprs/brief.md and carry it out.

**Interpretation:** Today `returning` takes `*` alone or bare names. It is to take every result column that the select list of a one-table `select` takes on `main`, over the written row: the row after an `insert`, an `update`, or an upsert, and the row as it was for a `delete`. `do nothing` gives no row. Aggregates stay SQLite's error, and a subquery is built only if the rule of the select list carries over exactly. The clock is read once for each statement, and a drawn value is drawn for each row. What an error of evaluation in `returning` leaves behind is measured in SQLite and done the same, or refused. Nothing of `returning` reaches the log. The column names are SQLite's. The work is checked by hand-written tests, a search of several thousand statements against SQLite, a profile `returning` in slot 30 of the generated checks, at least eight planted bugs, and an overlay test of the oracle itself. Another builder adds expressions to `values` on another branch, so `values` stays untouched.

**Inferred intent:** Applications write `returning id, lower(email) as email` and `returning *, unixepoch()`. They should get SQLite's answer, or an error, without a second statement.

### What I did

I read the spec, the roadmap, the notes of slice 14, of expressions, of upserts, and of joins, and the code of the statement pass and of the engine that `returning` and the select list run through.

### Why

`returning` and the select list have been two pieces of code with one rule. The select list grew, and `returning` stayed as slice 14 left it.

### What worked

The select list of the engine, `resultList` in `/internal/engine/results.go`, already resolves, measures, binds, and computes every form that the brief asks for, from a row of one table.

### What didn't work

Nothing failed here.

### What I learned

SQLite runs `returning` as a trigger that writes each row into a table of its own, so what it computes, it computes when the row is written and not when the row is read.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

None from this step.
