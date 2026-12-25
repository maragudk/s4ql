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

**Refusals name a rewrite that runs.** Each has a test that follows it, in `TestHunt` and `TestEngine_windowAdvice`.

- `nulls first` and `nulls last` in a window: a `case` before a comparison or an `in`, `(the text || the pattern) is null` before a `like`, with the escape character too, and leaving it out where it changes nothing. The advice was `is null` of the term, which no condition takes.
- `order by g is null, g` beside `group by g`: add the expression to the end of `group by` too. The message says so only where every column of the expression is a term of `group by`, and without `distinct` and parameters.
- `having count(*)`: write `<> 0` or `<> 0.0`. A text, a blob, `null`, a parameter, and a subquery get no advice.
- `exists (select count(*) from u)`: write `1 = 1`. With `group by`, `having`, or a `limit` of zero it is another form, and the message says which. An aggregate of nothing but columns of the statement around the subquery, as in `select id, exists (select max(t.id) from p) from t`, has none: in the select list SQLite computes it over the rows of the statement, which then has one row, and in a `where` it computes nothing. The message says only what is refused.
- `exists (select u.* from u)`: write `select 1`. The message says so only without such an aggregate, one that s4ql does not have, such as `json_group_array`, and one with a subquery in it, and without an alias that `where` names, or a `having` with `group by`. The same holds for the advice of a `not exists` and of a window function in the list of `exists`.
- A correlated subquery beside `group by` that reads a column outside it is refused as `column outside GROUP BY in a correlated subquery`, or without `group by` as `column beside an aggregate in a correlated subquery`. The advice was a subquery in `from`, which does not have that column.

### Known differences

- `select k from (select k, null as c from t) as x where c = 'a'` is refused, and SQLite gives no row. A column that is only `null` has the type of an integer everywhere but in a correlated subquery, so the message names a type that the column does not have. `x.c in (select ...)` of texts, `c || 'a'`, and `lower(c)` are refused in the same way. `cast(null as text)` runs.
- `select k * 2, (select count(*) from c where c.p = t.k) from t group by k * 2` names a rewrite that gives an error, since `k` stands in a term of `group by` and is none itself. Where the subquery reads `t.k * 2`, the rewrite runs.
- `order by b like '%' nulls last` in a window names a `cast` of `b` to text, which gives an error for a blob that is not UTF-8 or has a NUL.
- `exists (select count(*) from p limit 0)`, and one with `offset`, names to run the subquery alone first. It is refused there too, with a message of its own for the `limit` and the `offset`.
- `exists (select max((select ...)) from p)` and one with an aggregate that s4ql does not have, such as `json_group_array`, name no rewrite, since the aggregate can be one of the statement around the subquery.

### Open

- **A column outside `group by` in a correlated subquery names no rewrite.** `select u.id, (select count(*) from p where p.title = u.name) from u group by u.id` has one: `name` has one value for each `id`, so it can stand in `group by` too, and the groups in `from`. The pass cannot tell that where the key of the table is not in `group by`, and the refusal of such a column in the select list names none either.
- **An upload has `ObjectTimeout` for all of it.** A large commit object on a slow link fails its commit, and nothing tries it for ever.
- **The lease is not renewed while one change is applied,** such as the build of a large index, nor while the walk back through the log waits for a download. An instance that loses it starts over from the position that its cache has reached.
- **A legal statement of 4 MB still takes about 1 GB in the check.** A real bound would be a limit on the text, which is a question for Markus.
