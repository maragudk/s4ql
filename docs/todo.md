# To do

A builder records the decisions and notes of its step in the file of its piece of work, under a heading for its step; the first step of a piece of work creates the file. For slices 1 to 15 that is the file of the slice, `docs/todo/slice-NN.md`. From then on the file is named after the feature of the piece of work, such as `docs/todo/expressions.md`. An open item or a design question goes in the file of its area. An item is deleted when it is built. So two branches that work on different pieces of work never write to the same file.

A working list of things that are agreed but not built, and of design questions that are still open. The agreed rules are in [spec.md](spec.md), and the SQL that is supported and decided, by area, is in [roadmap.md](roadmap.md).

Each item is marked agreed or open. An agreed item carries the details that a builder needs who was not in the conversation. When an item is built, it is deleted from this list, and its reasoning moves next to the code as tests and doc comments. The code is then the source of truth for how it was done.

The list is in the directory [todo](todo), one file per area, one per slice of slices 1 to 15, and one per piece of work after them:

- [expressions.md](todo/expressions.md): expressions and functions, their evaluator, and time and randomness.
- [operators.md](todo/operators.md): the operators that sort, group, join, or hold rows, and the limit on their memory.
- [writing.md](todo/writing.md): the statements that write, upserts among them.
- [sql-front-end.md](todo/sql-front-end.md): the tokenizer, the parser, and the pass after it, what is open in them, and the known differences from SQLite.
- [driver.md](todo/driver.md): the public package and the `database/sql` driver.
- [storage-core.md](todo/storage-core.md): what is open or not built in the storage core.
- [snapshots.md](todo/snapshots.md): the piece of work snapshots, which shorten the open of an empty cache: the format, the writing by the holder, which is on by default, the check of a real log, and the open from one are built. Open is what becomes of the older ones, which nothing deletes.
- [storage-core-tests.md](todo/storage-core-tests.md): what the tests of the storage core and the simulation harness do not show yet.
- [ci.md](todo/ci.md): faults seen in CI's jobs that are not fixed.
- [mutation.md](todo/mutation.md): mutation testing: what is open in its rounds in CI, and the survivors of the last one.
- [performance.md](todo/performance.md): performance measurement, and the benchmark suite in `bench/`.
- [statement-cost.md](todo/statement-cost.md): the time that a statement takes beside its work, what was cut, and what is left.
- [wal-index.md](todo/wal-index.md): the memory-mapped wal-index.
- [storage-formats.md](todo/storage-formats.md): the manifest and the commit object.
- [sqlite-pin.md](todo/sqlite-pin.md): the version of SQLite that is pinned, what changed with the last move, and the checklist for the next one.
- [s3-client.md](todo/s3-client.md): the S3 client and S3's checksums.
- [vendoring.md](todo/vendoring.md): a module that vendors s4ql.
- [slice-02.md](todo/slice-02.md): slice 2 of the roadmap, parameters.
- [slice-03.md](todo/slice-03.md): slice 3 of the roadmap, transactions.
- [slice-04.md](todo/slice-04.md): slice 4 of the roadmap, the other types.
- [slice-05.md](todo/slice-05.md): slice 5 of the roadmap, several columns.
- [slice-06.md](todo/slice-06.md): slice 6 of the roadmap, `null`.
- [slice-07.md](todo/slice-07.md): slice 7 of the roadmap, `where` on `select`.
- [slice-08.md](todo/slice-08.md): slice 8 of the roadmap, `update` and `delete`.
- [slice-09.md](todo/slice-09.md): slice 9 of the roadmap, indexes.
- [slice-10.md](todo/slice-10.md): slice 10 of the roadmap, `if not exists` and `if exists`.
- [slice-11.md](todo/slice-11.md): slice 11 of the roadmap, `default` with a literal.
- [slice-12.md](todo/slice-12.md): slice 12 of the roadmap, a value on the left of a comparison.
- [slice-13.md](todo/slice-13.md): slice 13 of the roadmap, `order by` and `limit` on `select`.
- [slice-14.md](todo/slice-14.md): slice 14 of the roadmap, `returning` on `insert`, `update`, and `delete`.
- [slice-15.md](todo/slice-15.md): slice 15 of the roadmap, a scalar subquery in a `where`.
- [arithmetic.md](todo/arithmetic.md): the piece of work arithmetic, `+`, `-`, `*`, and `/` in `set` and in `where`.
- [text-functions.md](todo/text-functions.md): the piece of work text functions, `||`, `lower`, and `hex` in `set` and in `where`, and the piece of work `like`, `like` and `not like` with `escape`, a filter that serves no access; and the later functions, such as `length` and `substr`, and `cast`.
- [generated-workload.md](todo/generated-workload.md): the profiles and the random streams of the generated checks.
- [several-statements.md](todo/several-statements.md): the piece of work several statements in one `Exec`.
- [upserts.md](todo/upserts.md): the piece of work upserts, `insert ... on conflict (key) do nothing` and `do update`.
- [cache-checkpoints.md](todo/cache-checkpoints.md): the piece of work checkpoints and syncs of the cache, `synchronous = full`.
- [hegel.md](todo/hegel.md): the property-based tests with Hegel, beside the seeded checks.
- [update-order.md](todo/update-order.md): the piece of work the order in which an update changes its rows, which decides its error.
- [tracing.md](todo/tracing.md): the piece of work OpenTelemetry tracing, what holds for all of its spans, and the spans of the requests to S3.
- [tracing-core.md](todo/tracing-core.md): the spans of the storage core, their keys, and which outcomes are errors.
- [tracing-engine.md](todo/tracing-engine.md): the spans of the engine, for a statement and a transaction, and the text of a statement without its literals.
- [row-order.md](todo/row-order.md): the piece of work the order of the rows of a `select`, which is refused unless its rows have one order, `order by random()`, and the order of the rows of `returning`.
- [negative-zero.md](todo/negative-zero.md): the piece of work negative zero, which no `real` column holds, and the failure of a statement where the order of the rows decides between `0.0` and `-0.0`.
- [limit-order.md](todo/limit-order.md): the piece of work the order under a `limit`, which must be total, and a `limit` without `order by`, which is refused.
- [subquery-rows.md](todo/subquery-rows.md): the piece of work a scalar subquery that finds more than one row, which fails, and reads forward.
- [exact-errors.md](todo/exact-errors.md): the piece of work exact errors, which judges which evaluation error a statement gives by the rules of order.
- [refusals.md](todo/refusals.md): the piece of work a refusal before any value is computed, which no refusal of the engine comes after.
- [review-fixes-2.md](todo/review-fixes-2.md): the writer lock that nothing gave back and the errors of an insert with a `cast`, from the review by codex.
- [select-list.md](todo/select-list.md): the piece of work the select list, expressions and `as` aliases as result columns, a select without `from`, and comparisons and `exists` as values.
- [default-expressions.md](todo/default-expressions.md): the piece of work default expressions, `default (expression)` on a column of `create table`, stored as a tree in the commit format and computed by each `insert` that leaves the column out.
- [date-functions.md](todo/date-functions.md): the piece of work date functions, `strftime`, `current_timestamp`, `date()`, and the others of the current time, read from the host's clock once for each statement.
- [randomness.md](todo/randomness.md): the piece of work randomness, `randomblob` with the host's random bytes, computed anew for each row and each call.
- [in-list.md](todo/in-list.md): the piece of work IN of a list, `x in (a, b, ...)` and `x not in (...)` in a `where` and as a value, and then IN of a subquery, `x in (select ...)`, as a condition.
- [access.md](todo/access.md): how a statement's access is chosen: by fixed rules from the statement and the schema, never from the data, as a trial, in one ordered list.
- [key-lookups.md](todo/key-lookups.md): lookups by key for `in` of a list, and the rule that a `limit` runs where tied rows cannot be told apart, both built.
- [subqueries.md](todo/subqueries.md): the piece of work correlated subqueries, subqueries that name columns of the statement around them, in `where`, `on`, the select list, and `set`.
- [aggregates.md](todo/aggregates.md): the piece of work aggregates, `count`, `min`, `max`, `sum`, and `avg`, then `group by` with `having`, and the window functions `count(*) over ()` and `row_number()`.
- [joins.md](todo/joins.md) covers inner and left joins of two to eight tables, the order of the loops, and the index required for the inner lookup.
- [oracle.md](todo/oracle.md): the piece of work the oracle, what judges a statement that no model holds, the registry of the known differences from SQLite, and what its excuses still take.
- [names.md](todo/names.md): what a name stands for: one column with its table and without, a whole `real` in `returning`, and the refusals of names, subqueries, and parentheses.
- [json.md](todo/json.md): the piece of work JSON, `->` and `->>`, which read a value of a strict JSON document by its path, their refusals, and the known differences from SQLite.
- [agent-skill.md](todo/agent-skill.md): an agent skill for s4ql's dialect, the forms it supports and the rewrites of those it refuses, agreed and not built, with notes on the rewrites that are known.
- [or.md](todo/or.md): the piece of work `or`, `or` and parentheses around conditions in `where`, `on`, and `having`, a filter that serves no access.
- [distinct.md](todo/distinct.md): the piece of work `select distinct`, its refusals, its known differences from SQLite, and `count(distinct x)`.
- [cte.md](todo/cte.md): common table expressions and subqueries in `from`, alone there and as tables of a join, both built, and `with recursive` refused.
- [answers.md](todo/answers.md): a CTE or a subquery in `from` whose columns fail beside a window function, and two aggregates of `randomblob` over one, with the known differences from SQLite.
- [union.md](todo/union.md): the piece of work `union all` and `union`, its decisions, its known differences from SQLite, and the refusal of `intersect` and `except`.
- [params.md](todo/params.md): the piece of work parameters, `?1`, `:name`, `@name`, and `$name` beside `?`, one kind in each statement, and arguments by position or by name.
- [insert-select.md](todo/insert-select.md): the piece of work `insert ... select`, its decisions, its refusals, and its known differences from SQLite.
- [review-codex-engine.md](todo/review-codex-engine.md): the engine findings of the second review by codex, of 2026-12-25: names in subqueries, and what each fix decided.
- [schema.md](todo/schema.md): the decisions on foreign keys, primary keys of several columns, `unique` constraints, `alter table ... add column`, `drop column`, `rename column`, and `rename to`, and on reading the schema from `sqlite_master`, all built, and what is open for each.
- [review-fixes.md](todo/review-fixes.md): what was done about the findings of the deep reviews, their known differences from SQLite, and what is open.
- [review-codex-core.md](todo/review-codex-core.md): what was done about the findings of the second review by codex on the lease, the commit, and the cache, the decisions, and what is open.
- [next-forms.md](todo/next-forms.md): the next forms of queries, all built, and the forms that stay refused.
