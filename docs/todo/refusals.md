# Refusals

The piece of work: a statement that s4ql refuses as not supported is refused before any value is computed and before any row is read.

## The refusals that came after a value was computed

Found by the builder of the piece of work on 2026-12-01, by reading every place in `internal/engine` that builds a `*stmt.NotSupportedError` or an error that wraps `stmt.ErrNotSupported`, and by running each refusal with a failing constant in front of it, `? / ?` with 0 or `? || ?` too long, on an empty table and on one with rows.

Two refusals came after something was computed or read. Both need nothing computed, so both are fixed in this piece of work:

- **The type of a value of `set` of an `update`.** `update.check` refused it when the statement ran: after the constants of `set` and `where`, after the subqueries, after the access, and after `NOT NULL` of a constant `null`, which reads the table to see whether the update finds a row. So `update t set n = ? || ?` into an `int` column, with a text that is too long, gave `string or blob too big`, and `update t set s = ? / ?` into a `text` column, with 0, gave the evaluation error, where `do update` refused both. The type of a value is known without computing it: the statement pass accepts in `set` a literal, a `?`, `null`, a column, and arithmetic, `||`, `lower`, and `hex` over those, and `expr.Program.Bind` types each from the types of its leaves, an argument by its value once bound.
- **The type of a value of the row that an upsert with `do update` inserts.** `insert.check` refused it when the statement ran, after `build.doUpdate` had computed the parts without a column of `do update`. So `insert into t (k, s) values (1, 2) on conflict (k) do update set n = ? / ?`, with 0, gave the evaluation error.

Every other refusal of the engine already came before anything was computed, which the probes showed for each:

- An argument that no column holds (`checkArguments`), before the statement is built.
- The types of the `where` of a `select`, an `update`, a `delete`, a subquery, and `do update` (`build.types`, `subqueries` in `subquery.go`), and the type of an argument in its place in an expression (`expr.Program.Bind`), all when the statement is built.
- A subquery of `*` of more than one column, a [correlated subquery](subqueries.md#refusals-of-correlated-subqueries) of a form that does not run, and a `limit` of a subquery without a total order, when the statement is built.
- A `limit` without `order by` and the argument of a `limit` (`totalOrder`, `limitCount`), before `build.compute`.
- The type of a value of `set` and of `where` of `do update` (`build.doUpdate`), before `build.parts`.
- A table or an index whose statement is too long for the cache, and an index of more than `core.MaxIndexColumns` columns: these statements compute nothing.

None needs a computed value by its nature.

## The engine and its hand tests

Built by the builder of the piece of work on 2026-12-01.

- **The update** checks the types of `set` in `build.change`, with `update.checkTypes`, the path of `do update`, after `update.bind` and before the types of `where`; `update.check` keeps only `NOT NULL`. So the type of `set` comes before the type of `where`, as in `do update` and as the constants come, `set` first. Before, the type of `where` came first; `TestEngine_update` and `TestEngine_valueFirst` pinned that, and now pin the new order.
- **In a read-only transaction** the engine keeps what it did: SQLite's `attempt to write a readonly database` comes before any type of `set`, of an update and of `do update`. For an update and a delete it comes after the refusals of the types of `where`; for `do update` it comes before them, since `build.doUpdate` returns before any type is checked there, as it checks no type of the proposed row of a plain insert there either. `build.change` binds no expression of `set` there, so that a literal inside one that is too long does not fail where SQLite refuses the write first. `TestEngine_arithmetic` pins both.
- **The upsert with `do update`** checks the types of its proposed row in `build.doUpdate`, with `insert.checkTypes`, after the types of `set` and `where` of `do update`, which came first before too, and before `build.parts`. So the type of the proposed row comes before its `NOT NULL` there. `NOT NULL` stays in `insert.check`, when the statement runs: SQLite's error there sets the count of changes to 0, which an error of the build does not (`checked` and `built` in the engine). An insert without `do update`, also with `do nothing`, computes nothing and keeps SQLite's order, `NOT NULL` first.
- **What the engine gives for the cases of the brief:** `update t set n = ? || ?` into an `int` column, with a text that is too long, and `update t set s = ? / ?` into a `text` column, with 0, are both "not supported", as in `do update`, on an empty table too, behind a failing constant of `where`, a subquery of more than one row, `NOT NULL` of a constant `null` or of a value per row, and with `returning`. Inside a write transaction the statement fails and the transaction goes on.

## The generated checks

Built by the builder of the piece of work on 2026-12-01.

- **The rule of an update without arithmetic,** `stmttest.UpdateRule`, gives the type of `set` before the types of `where`, and before `NOT NULL`, whether the update finds a row or not; it no longer asks whether it does, so its `found` parameter is gone. The engine's `typeRule`, the simulation, and the driver check share it.
- **A statement with arithmetic or text:** `pair.checkArithmetic` and `pair.checkUpsert` fail any answer but "not supported" where a refusal of `stmttest.ArithmeticRefusals` or `stmttest.UpsertRefusals` is due, but SQLite's `string or blob too big` of a literal or an argument that is too long (`pair.leafTooLong`). The engine measures an argument, a literal alone, and the count of a `limit` with the lengths, after the refusals of a subquery's shape (more than one column, correlated) and before every other refusal of the build. It measures a literal inside an expression when it binds the expression: one of `set` before the types of `set`, and in a read-only transaction not at all, since `set` is not bound there; one of `where`, on either side and also inside a subquery, after the types of `set`, condition by condition among the refusals of `where` in the order of the text, and before the refusals of a `limit` and of the order. A refusal of the statement pass, such as a number in a concatenation, comes before every length. So `update t set s = 1 where s = lower('<1001 bytes>')`, at a limit of 1000, gives "not supported", and `update t set s = 1 where s = '<1001 bytes>'` gives `string or blob too big`; `TestEngine_text` pins both. Before, an evaluation error, a subquery's error, or `NOT NULL constraint failed` passed there where SQLite or the walk of `stmttest.FirstFailure` justified it. `FirstFailure` says that it walks only a statement that nothing refuses.
- **The proposed row of an upsert with `do update`:** `stmttest.UpsertRefusals` gives the refusal of its type also where the row gives `null` to a column that does not take it.
- **The subqueries.** The checks of [subquery-rows.md](subquery-rows.md), steps 2 to 4, accepted an error of a subquery in place of a refusal of `set`, and the driver check held a refused update to `ErrSubqueryRows` where a subquery found two rows. Now the refusal always comes first:
  - `subqueryRule` (`subquery_test.go`) gives the rule of `set` after the correlated name and before the conditions, and has no `set` parameter and no values of the subqueries any more; `subqueryRuleOf` and `foundQuery` are gone. `pair.checkType` no longer passes an update whose subquery failed where the rule of `set` refused it, and `run.subqueryRows` holds every statement to the rules, also an update with arithmetic to `arithmeticRefusals`.
  - The driver check's `pair.subqueryRefusal` has no `set` parameter, and `pair.dueSubqueryRows` takes no refused run as one that came past its subqueries.
  - `run.flattened` fails a refused statement whose subqueries the engine computed, and the two kinds of `TestSimulation.kinds` that counted such statements are gone.
- **Counts.** `TestDifferential.kinds` no longer requires "reached: arithmetic with a column in WHERE of a update, an evaluation error: s4ql: real result that is not finite": the refusals now catch some of those updates first, and no profile reaches the kind three times (arithmetic, several, and textfunctions reach it twice each). The recounts of `TestDifferential.tsv`, `TestConn_differential.tsv`, `TestSimulation.tsv`, and the driver check's `TestGenerated.tsv` move refusals up and evaluation errors, `NOT NULL constraint failed`, and subquery errors down.
- **Open: `pair.leafTooLong` accepts more than the engine's order.** It accepts `string or blob too big` wherever a literal or an argument is too long, also where the engine gives a refusal first: a too-long literal inside an expression of `where` behind a refusal of `set`, or behind a refusal of an earlier condition. So an engine that gave the error of a computed text that is too long in place of such a refusal would pass there, for a statement that has both. Making it exact needs the position of each refusal, which `stmttest.ArithmeticRefusals` does not give; it belongs with the order below. Found by the review of pull request #265.
- **Open: a read-only transaction treats `do update` differently from an update.** For an update the refusal of a type of `where` comes before SQLite's `attempt to write a readonly database`; for `insert into t values (1, 'a') on conflict (k) do update set n = 1 where excluded.s = 1` the read-only error comes. It was so before this piece of work. Whether `do update` should check the types of its `where`, and of its proposed row, before the read-only error is open.
- **Open: no generated check reaches an upsert.** The generators of `stmttest` write no upsert yet ([upserts.md](upserts.md)), so only `TestEngine_upsert` and `TestPair_upsert`, on the fixed list `upsertCases`, guard the order in `build.doUpdate`: the review of pull request #265 planted `insert.checkTypes` after `build.parts`, and only those two failed. The new branches of `pair.checkUpsert` and `stmttest.UpsertRefusals` are exercised only on that list until the upsert workload exists.
- **Open: an order for `stmttest.ArithmeticRefusals`.** The rule lets the set become an order, since every refusal now comes before anything is computed, but the order is the engine's across several passes: the correlated name before the lengths, the operands of `set` as they are bound in the order of the text, the classes of `set` in the order of the table, the operands and the types of `where` and of each subquery, the argument of a `limit`, and the order under a `limit`. Writing that order into the rule is a piece of work of its own, with the hand tests of the engine as its reference.

## Comparisons between values

Since 2026-12-22 the statement pass gives neither `value compared with a value` nor `value before IN`, and gives `value before IS` only for a literal and for a value after a sign. [Comparisons between values](expressions.md#comparisons-between-values) says what they mean. The engine adds one refusal, `subquery of * of more than one column beside a value`, with the other refusals of the shape of a subquery, and refuses two values of different classes with the types of the `where`, in the order of the text. Both come before anything is computed.

## Rewrites in the messages

Built on 2026-12-25, as agreed with Markus on 2026-12-22. No refused form runs that did not run before.

### Decisions

- **One list, `stmt.Refusals`, has an entry for every form that is refused,** by the statement pass, the engine, and the driver: the clause, the advice in words, an example, and what to write for the example. An entry whose form has no rewrite as one statement says "no rewrite as one statement is known to give these rows", and what to do in its place. Tests read the source for every text that builds a refusal and fail for one without an entry or advice, and for an entry that nothing gives.
- **The message ends with the whole statement to write** where the text alone gives it (`respell`). It writes all the forms that it has rules for at once, so that a statement with several refused forms takes one step and not several.
- **No statement rather than a doubtful one.** A text over 20,000 bytes, an operand that calls `randomblob` and would be computed twice, a name that could stand for something else after the change, conditions nested so deeply that writing them out would grow without end, a text or a blob as a condition, a collation inside a value that is compared, sorted, or grouped, and an insert of several rows with `or replace` get advice in words.
- **What must hold stands before the statement,** where only the tables or the arguments can say it: a column named `true`, a row that breaks `not null`, the rows and defaults of a replaced row and the rows that reference it, and an argument that stands alone as a condition. The order of the arguments is there where it changes.
- **`<primary key>` is a mark that is no SQL.** `insert or replace` needs the key of the table, which the pass does not know, so the statement cannot run before somebody puts the key in.
- **"It is refused in turn for"** another form is in the message where the pass knows that the statement does not run either. What the engine refuses, such as a `limit` that can tie or a type, comes when the statement runs.
- **The advice for a `limit` names the primary key alone.** It said "a unique key, such as its primary key", and the columns of a unique constraint do not count ([limit-order.md](limit-order.md)).
- **Telemetry:** the event and the span of a refused statement have `statement.refused`, the name of the entry, and `statement.refused.rewrite`, whether the message held a statement.
- **[docs/dialect.md](../dialect.md)** lists what runs and every entry, for an agent that writes queries. `TestDocument` compares its lists with `stmt.Refusals`, and `TestEngine_dialect` runs its statements.

### What the statements of real applications get

The 657 refused runtime statements of [the study](../research/gaps-2026-12-25.md), measured again with its program. The study's own rewriter made 496 of them run, and 161 were left. Before this step, 299 of the 496 had a message without advice.

| The first message has | Of the 496 | Of the 161 |
| --- | ---: | ---: |
| a statement, which runs as it stands | 360 | 15 |
| a statement, which is refused for another form | 20 | 26 |
| advice in words alone | 115 | 113 |
| no advice | 0 | 0 |
| nothing: the statement runs since the study | 1 | 7 |

- **Of the 360, 97 end in an error of SQLite's,** such as `NOT NULL constraint failed`, because the program passes NULL for each argument. The study counted those as running.
- **The 115 are forms that the text cannot decide:** 87 are a `limit` without an `order by`, or under one that can tie, 10 are `json_each` in an `in`, 9 a `strftime` for an integer column, and 9 single cases, such as an `offset` without an `order by`. The study's rewriter runs them all by doing what the words say.
- **The 139 of the 161 that do not run** say what to do in several statements or in the application. The largest groups are JSON and functions that s4ql does not have (32), `insert ... select` (15), a `with` before a write (14), and time values other than `'now'` (6).
- **Every other refusal of the study has advice too:** pragmas, migrations, seeds, introspection, transactions, tables, indexes, views, and triggers.

### Known differences from SQLite

The first six are what the message says before the statement, so a reader who checks it gets SQLite's rows:

- **`insert or ignore into t values (1, null)`, where the column is `not null`:** SQLite leaves the row out. The statement with `on conflict do nothing` gives `NOT NULL constraint failed`.
- **`insert or replace into t (k, u) values (1, 'a')`, where another row has `u = 'a'` under a unique constraint:** SQLite deletes that row too. The upsert gives `UNIQUE constraint failed`.
- **`insert or replace into t (k) values (1)`, where a row of another table references that of `k = 1` with `on delete cascade` or `on delete set null`:** SQLite deletes the row of the other table, or sets its column to `null`. The upsert leaves it as it is.
- **`insert or replace into t (k, n) values (1, null)`, where `n` is `not null default 0`:** SQLite stores 0. The upsert fails.
- **`select k from t where ?` with the text `'1'`:** SQLite takes the text for a number. s4ql refuses the text beside the number of `? <> 0`.
- **`select k from t where a = true`, where the table has a column `true`:** SQLite reads the column. The statement has 1.
- **`insert or replace` into a table whose columns are all in the primary key:** the statement ends with `do nothing`, which counts and returns no row where SQLite counts and returns the replaced one. The message says so.
- **`select +c` and `select c collate binary`:** SQLite gives no declared type for the column, and gives one for the `c` of the statement. The values are the same.
- **`select Title from t order by k limit 2 offset 1`, where the column is `title`:** SQLite names the column of the result `title`, and that of the statement, which reads it from a subquery, `Title`.
- **`k collate nocase < n`, where both columns are numbers:** SQLite compares numbers, whatever the collation. The statement compares `lower(k)` with `lower(n)`, which s4ql refuses for a number. The same holds for a value that is a text or a number, such as `min(s, n) collate nocase`.
- **A comparison with a collation in it, made a text and compared again,** as in `select x from (select s collate rtrim = 'a' as x from t) as q where cast(x as text) = '1 '`: SQLite carries the collation from the inner comparison to the outer one, and the statement does not.
- **`select iif(s, 1, 0) from t`, where `s` is a text:** SQLite reads a number from the start of the text. The statement has `s <> 0`, which s4ql refuses for its types. The same holds for a column that a subquery, a CTE, or a query around this one gives a text, as in `with e as (select d -> '$.done' as done from t) select 1 from e where not done`.
- **`select (select max(a.k) from b) from a`, an aggregate of the outer query in a subquery, with an `offset`:** the statement moves it into a subquery, where SQLite refuses it. s4ql refuses an aggregate of columns outside its subquery alone.

### Open

- **Forms that are only another spelling,** counted in the study's 657 statements, in case one of them is to run after all: named parameters 137, `is` with a value 40, `insert or replace` and `replace` 41, names in backticks 36, `true` and `false` 25, `using` 19, `insert or ignore` 10, qualified names in a write 9, `indexed by` 8, an expression in `order by` 6, a unary `+` 5, `collate nocase` 5, numbered parameters 5, `between` 4, `offset` 3, comma joins 3, and parentheses 3.
- **The rewrite of `offset` reads and numbers every row before the page,** as SQLite reads them. Paging by key, which the advice in words has, does not.
- **The conditions could be checked by the engine,** which knows the tables and the arguments, and the message could then leave out those that hold and name the primary key. The message would come from the engine and not from the pass.
