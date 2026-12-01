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
