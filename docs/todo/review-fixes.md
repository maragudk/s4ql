# Fixes from the deep reviews

Several reviews by reading, of the driver, the core, the writes, the aggregates, the subqueries, the spools, and the formats, and what was done about their findings.

## First batch (2026-12-25)

**A chain of operators no longer overflows the stack.** `select 1+1+…` with 300,000 terms ended the process. The parser reads such a chain in a loop, so its limit on nesting does not bound it, and the statement pass called itself for each operator before it compared the depth with SQLite's 1,000.

- `recognizer.operators`, `ast.Walk`, and `joinedIn` walk in loops. No other walk before the check of the depth calls itself for each operator: 31 kinds of chains of 200,000 terms, at 32 places of a statement, and 37 other long statements ran with a stack of 64 MB.
- The refusals and their offsets are as before.

**The check of a statement takes less memory.** Bytes allocated by `stmt.Check` for each byte of a text of 100,000 parts:

| Part | Before | Now |
| --- | --- | --- |
| A row `(1)` of an `insert` | 564 | 260 |
| A result column `1` | 2,480 | 681 |
| A value of `in` in `where` | 1,661 | 470 |
| A condition `k = 1` under `or` | 275 | 93 |
| A row `(?,?)` | 471 | 287 |

- The recognizer keeps the nodes that it accepted in a slice and not in a map, which only a refusal needs. The parser drops the tokens that it has passed. `ast.Walk` no longer reads tokens through reflection. Lists are made at their size.
- What is left is the tree, the tokens, and the statement itself, whose `Expression` is large.

**The timeout of a download bounds the store, not the replay.** `Options.ObjectTimeout` was around the download and the replay together, so a commit object that took longer to apply was downloaded and applied from its start for ever.

- This holds for a download that a replay applies, and for the one that reads back a commit object after an upload without an answer.
- The store has the timeout to answer, and as long again for each part of the content. Applying what was read has no timeout, and ends with the context of the instance.
- `host.Host.WithIdleTimeout` gives a context with a timer that the reader starts before each read and stops after it.

**A column of a body that is only `null` meets every type in a correlated subquery.** `select x.k from (select k, null as c from t) as x where not exists (select 1 from u where u.s = x.c)` runs, where `x.c` counted as an integer.

**A window numbers the rows of a partition for `limit` in either spelling.** `partition by lower(t.g)` and an alias of `lower(g)` are one term.

**A crash leaves no spool file.** The next open of a cache removes the empty files `<cache>-spool-<number>` that a crash left between the creation of a file and its removal from the directory.

**What some refused forms can be written as.** The rewrites that are known are in the [notes for the agent skill](agent-skill.md). Two forms have none:

- `exists (select max(t.id) from p)`, whose aggregate is of nothing but columns of the statement around the subquery. In the select list SQLite computes it over the rows of the statement, which then has one row, and in a `where` it computes nothing.
- A correlated subquery beside `group by` that reads a column outside it, refused as `column outside GROUP BY in a correlated subquery`, or without `group by` as `column beside an aggregate in a correlated subquery`. A subquery in `from` does not have that column.

### Known differences

- `select k from (select k, null as c from t) as x where c = 'a'` is refused, and SQLite gives no row. A column that is only `null` has the type of an integer everywhere but in a correlated subquery, so the refusal is for a type that the column does not have. `x.c in (select ...)` of texts, `c || 'a'`, and `lower(c)` are refused in the same way. `cast(null as text)` runs.

### Open

- **A column outside `group by` in a correlated subquery is refused where it has one value for each group.** In `select u.id, (select count(*) from p where p.title = u.name) from u group by u.id`, `name` has one value for each `id`, so it can stand in `group by` too, and the groups in `from`.
- **An upload has `ObjectTimeout` for all of it.** A large commit object on a slow link fails its commit, and nothing tries it for ever.
- **The lease is not renewed while one change is applied,** such as the build of a large index, nor while the walk back through the log waits for a download. An instance that loses it starts over from the position that its cache has reached.
- **A legal statement of 4 MB still takes about 1 GB in the check.** A real bound would be a limit on the text, which is a question for Markus.
