# Diary: The order of names, and `group by` and `order by` by alias or position

Two small corrections of names. A join must give the error that SQLite gives when names in several clauses are wrong, and `group by` and `order by` must take a position in the select list and an alias of it.

## Step 1: The requirements

**Author:** names-order builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-names-order/brief.md and carry it out.

**Interpretation:** First, measure in which order SQLite resolves the names of a join's clauses, write that order in the roadmap, and make s4ql's errors come in it. Remove the item from `/docs/todo/joins.md`. The profile `joins` also draws a bare column name that one table has, and an ambiguous one. Second, build `group by 1`, `group by alias`, `order by 2`, and `order by alias` wherever the expression they stand for is supported there today, by SQLite's rules for a name that both a column and an alias have. A position out of range gives SQLite's error. `1+0` and a parameter are no positions. What stays refused names a rewrite that runs. The branch adds no profile: it extends `joins` and `aggregates`, and says which of their digests and rows moved. Eight planted bugs or more, a search of several thousand statements against SQLite, and an overlay test of the oracle check the work.

**Inferred intent:** Applications and generated SQL write `group by 1` and `order by total desc` all the time, and a wrong statement should get the error that SQLite's users know.

