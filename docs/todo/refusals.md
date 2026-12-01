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
- A subquery of `*` of more than one column, a correlated subquery, and a `limit` of a subquery without a total order, when the statement is built.
- A `limit` without `order by` and the argument of a `limit` (`totalOrder`, `limitCount`), before `build.compute`.
- The type of a value of `set` and of `where` of `do update` (`build.doUpdate`), before `build.parts`.
- A table or an index whose statement is too long for the cache, and an index of more than `core.MaxIndexColumns` columns: these statements compute nothing.

None needs a computed value by its nature.

## The engine and its hand tests

Built by the builder of the piece of work on 2026-12-01.

- **The update** checks the types of `set` in `build.change`, with `update.checkTypes`, the path of `do update`, after `update.bind` and before the types of `where`; `update.check` keeps only `NOT NULL`. So the type of `set` comes before the type of `where`, as in `do update` and as the constants come, `set` first. Before, the type of `where` came first; `TestEngine_update` and `TestEngine_valueFirst` pinned that, and now pin the new order.
- **In a read-only transaction** the engine keeps what it did: SQLite's `attempt to write a readonly database` comes before any type of `set`, of an update and of `do update`, and after the refusals of the types of `where`. `build.change` binds no expression of `set` there, so that a literal inside one that is too long does not fail where SQLite refuses the write first. `TestEngine_arithmetic` pins both.
- **The upsert with `do update`** checks the types of its proposed row in `build.doUpdate`, with `insert.checkTypes`, after the types of `set` and `where` of `do update`, which came first before too, and before `build.parts`. So the type of the proposed row comes before its `NOT NULL` there. `NOT NULL` stays in `insert.check`, when the statement runs: SQLite's error there sets the count of changes to 0, which an error of the build does not (`checked` and `built` in the engine). An insert without `do update`, also with `do nothing`, computes nothing and keeps SQLite's order, `NOT NULL` first.
- **What the engine gives for the cases of the brief:** `update t set n = ? || ?` into an `int` column, with a text that is too long, and `update t set s = ? / ?` into a `text` column, with 0, are both "not supported", as in `do update`, on an empty table too, behind a failing constant of `where`, a subquery of more than one row, `NOT NULL` of a constant `null` or of a value per row, and with `returning`. Inside a write transaction the statement fails and the transaction goes on.

## The generated checks

Built by the builder of the piece of work on 2026-12-01.

- **The rule of an update without arithmetic,** `stmttest.UpdateRule`, gives the type of `set` before the types of `where`, and before `NOT NULL`, whether the update finds a row or not; it no longer asks whether it does, so its `found` parameter is gone. The engine's `typeRule`, the simulation, and the driver check share it.
- **A statement with arithmetic or text:** `pair.checkArithmetic` and `pair.checkUpsert` fail any answer but "not supported" where a refusal of `stmttest.ArithmeticRefusals` or `stmttest.UpsertRefusals` is due, but SQLite's `string or blob too big` of a literal or an argument (`pair.leafTooLong`), which comes with the lengths, before the refusals. Before, an evaluation error, a subquery's error, or `NOT NULL constraint failed` passed there where SQLite or the walk of `stmttest.FirstFailure` justified it. `FirstFailure` says that it walks only a statement that nothing refuses.
- **The proposed row of an upsert with `do update`:** `stmttest.UpsertRefusals` gives the refusal of its type also where the row gives `null` to a column that does not take it.
- **The subqueries.** The checks of [subquery-rows.md](subquery-rows.md), steps 2 to 4, accepted an error of a subquery in place of a refusal of `set`, and the driver check held a refused update to `ErrSubqueryRows` where a subquery found two rows. Now the refusal always comes first:
  - `subqueryRule` (`subquery_test.go`) gives the rule of `set` after the correlated name and before the conditions, and has no `set` parameter and no values of the subqueries any more; `subqueryRuleOf` and `foundQuery` are gone. `pair.checkType` no longer passes an update whose subquery failed where the rule of `set` refused it, and `run.subqueryRows` holds every statement to the rules, also an update with arithmetic to `arithmeticRefusals`.
  - The driver check's `pair.subqueryRefusal` has no `set` parameter, and `pair.dueSubqueryRows` takes no refused run as one that came past its subqueries.
  - `run.flattened` fails a refused statement whose subqueries the engine computed, and the two kinds of `TestSimulation.kinds` that counted such statements are gone.
- **Counts.** `TestDifferential.kinds` no longer requires "reached: arithmetic with a column in WHERE of a update, an evaluation error: s4ql: real result that is not finite": the refusals now catch some of those updates first, and no profile reaches the kind three times (arithmetic, several, and textfunctions reach it twice each). The recounts of `TestDifferential.tsv`, `TestConn_differential.tsv`, `TestSimulation.tsv`, and the driver check's `TestGenerated.tsv` move refusals up and evaluation errors, `NOT NULL constraint failed`, and subquery errors down.
- **Open: an order for `stmttest.ArithmeticRefusals`.** The rule lets the set become an order, since every refusal now comes before anything is computed, but the order is the engine's across several passes: the correlated name before the lengths, the operands of `set` as they are bound in the order of the text, the classes of `set` in the order of the table, the operands and the types of `where` and of each subquery, the argument of a `limit`, and the order under a `limit`. Writing that order into the rule is a piece of work of its own, with the hand tests of the engine as its reference.
