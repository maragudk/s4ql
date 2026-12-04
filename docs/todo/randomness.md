# Randomness

The decisions and notes of the builders of the piece of work "randomness". Markus agreed on 2026-12-02 to the order: after [the select list](select-list.md) come [date functions](date-functions.md), and then a `default` of an expression with `randomblob`. Its first step is `randomblob`, so that goqite's id, `'m_' || lower(hex(randomblob(16)))`, works. goqite is the milestone, not the specification. Markus agreed on 2026-11-24 that random bytes come from the host ([expressions.md](expressions.md)). A `default` of an expression is a piece of work of its own, on branch `default-expression`, and `randomblob` in a `default` stays refused here.

## randomblob

Built on 2026-12-04 on branch `randomblob`, in the statement pass, the evaluator, the engine, and the driver.

```sql
update goqite set id = 'm_' || lower(hex(randomblob(16)));
select randomblob(16);
```

### What is supported

- **The form.** `randomblob(N)` gives a blob of N bytes. The typed form of the pass is one `ExprCall` of `stmt.FuncRandomblob` with the length as its operand.
- **The length** is an integer expression: a literal from 1, a parameter, an INT or INTEGER column, or arithmetic of them, such as `randomblob(? + 1)`, `randomblob(n * 2)`, and `randomblob(-(-n))`.
- **The places** are those of `strftime`: the `set` of an update, a `where` and its comparisons, on either side, the select list, also of a select without `from`, `do update set` and its `where`, and the `where` of a scalar subquery and of an `exists`.
- **The result is a blob,** of the class blob in the rule of exact types: it goes into a BLOB column and compares with a BLOB column. `hex` takes it, and so `lower(hex(...))` and `||` over `hex(...)` work on it.
- **The bytes** come from the host, `host.Host.Random`: `crypto/rand` on the production host, and the stream of the seed in the simulation (`internal/sim`), also in the simulator of the site. The evaluator takes them through `expr.Env{Now, Random}`, which `Program.Bind(args, limit, env)` takes in place of its old argument `now`.
- **The length limit.** A length above the limit fails with SQLite's `string or blob too big` (`expr.ErrTooLong`), before anything is allocated or drawn. A length equal to the limit works: SQLite counts the bytes of the blob alone, where it counts one byte more for a text.
- **Storage.** A write stores the blob. No storage format changed. The commits hold rows, so a replay into an empty cache gives the same blobs and draws nothing.
- **Telemetry.** Nothing is new. The bytes are on neither the span nor the event, and the annotation of a statement is its SQL text, as agreed on 2026-11-26.

### The rule

An expression that calls `randomblob` is never a constant. It is computed anew for each row and at each call, wherever it stands, also without a column. The rule is in [the roadmap](../roadmap.md#order-of-rows-and-expressions).

- **Each call draws.** Two calls in one row give two blobs, and each row gets its own.
- **It never serves the access.** It is no key of a lookup and no bound of a range: `where b = randomblob(4)`, with an index on `b`, filters each row that is read.
- **In `set`** it is computed for each row that the update changes.
- **In `do update`** it is no part that is computed once before the insert. A part of it without a column and without `randomblob`, such as `? + 1` in `randomblob(? + 1)`, still is, as SQLite factors constant arguments.
- **A subquery is still computed once,** and its calls of `randomblob` are made for the rows that the subquery reads, once. The select list of an `exists` is never computed, so it draws nothing.
- **A result column that `order by` sorts by through its alias** is computed once for each row, and shows the value that it sorted by. The pass refuses an alias that `order by` names twice, so each item has one term.
- **Nothing is drawn** with `limit 0`, by a refused statement, by one with the wrong number of arguments, or by one that fails before a row. Refusals come before any value.
- **The draws are deterministic for a seed.** Their number and their order follow from these rules alone.
- **An update that draws reads its rows once.** An `update` whose `set` or `where` calls `randomblob` reads its rows in SQLite's order, the order of the rule of an update, and is never replayed in another order. It checks `NOT NULL` on each row that it changes, as an update with a value computed for each row does, because a second read of its rows would draw again.
- **The places of the engine that computed a value once** now ask `stmt.Expression.Random`, or `stmt.Expression.PerRow`, which is true for an expression with a column or with a call of `randomblob`: the conditions of a `where` (`build.arithmetic` in `operator.go`), the constants of `set` (`update.evalConstants`), the parts of `do update` (`build.parts` in `upsert.go`), and the check of `NOT NULL` before the run of an update and its replay (`update.draws`). A comparison of an expression now compares blobs by their bytes (`scalarOf`, `protoScalar`, and `compareScalars` in `expression.go`). The evaluator folds no constants, so nothing changed there.

### What is refused

SQLite takes any argument as the length: it reads it as a 64-bit integer and gives one byte for a length below 1. s4ql refuses these quirks, or fails for them. Each refusal below has a message of its own and comes before any value is computed, so a refused statement draws nothing.

- `length of randomblob below 1` for an integer literal below 1, at the pass: `randomblob(0)` and `randomblob(-5)`. SQLite gives one byte.
- `real as the length of randomblob`, `text as the length of randomblob`, `blob as the length of randomblob`, and `NULL as the length of randomblob` for a literal of that type. SQLite gives 2 bytes for `2.7`, 16 for `'16'` and for `x'3136'`, and one for `'abc'` and for NULL. A call of `randomblob` as the length is a blob too.
- `real as the length of randomblob` also for arithmetic whose type is real, such as `randomblob(n + r)` with `r` REAL, and `randomblob(? + 1)` with a real argument.
- `column of type REAL as the length of randomblob`, and the same for TEXT and BLOB, for a column of another type than INT or INTEGER.
- `argument 1 as the length of randomblob, which is a real`, and the same for text and a blob, for an argument of that type, at the binding.
- **A length that is known only when it is computed,** from a NULL argument, a NULL column, or arithmetic that gives 0 or less, is the evaluation error `expr.ErrRandomLength`: `s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset N)`. The driver gives it as `s4ql.ErrEvaluation`, with no kind of its own, as it gives `ErrTimeRange` of `strftime`. SQLite gives one byte.
- `random other than randomblob` for `random()`.
- `function other than lower, hex, strftime, or randomblob` for every other function. It was `function other than lower, hex, or strftime`.
- `wrong number of arguments` for `randomblob()` and `randomblob(1, 2)`, as before.
- **As a blob,** `randomblob(4) || 'x'` is `blob in a concatenation`, and `randomblob(4) + 1` is `blob in arithmetic`.
- **The other places keep their refusals:** `function call` in `values`, `result column other than a column or *` in `returning`, `index on an expression` in an index, and `DEFAULT of an expression` in a `default`.

### The tests

Random bytes cannot be compared with SQLite's, so the tests judge `randomblob` in three ways: by its shape against SQLite's own function, exactly with one stream of bytes on both sides, and by counting the draws.

- **SQLite's own `randomblob` is the oracle of the shape:** the type, the length, and the errors, for every kind of length. `TestConn_AddTestRandomblob` in `internal/sqlite` and `TestRegister` in `internal/sqlite/crosscheck/mattnrandom` hold the replacement below to it.
- **One stream on both sides.** `fixedrandom.Fill`, of the package `internal/sqlite/fixedrandom`, gives the bytes of a blob as a pure function of its length: it mixes the length and the number of each chunk of 8 bytes as splitmix64 mixes its state. C code in `internal/sqlite/fixedrandom.h` gives the same bytes as a `randomblob` in place of SQLite's, and `sqlite.Conn.AddTestRandomblob` registers it on the connection of a test. A rule of depguard in `.golangci.yml` keeps `fixedrandom` out of code that is no test.
- **mattn's copy of SQLite** gets the function from `internal/sqlite/crosscheck/mattnrandom`, through an automatic extension (`sqlite3_auto_extension`), since mattn's connect hook gives no handle of its connection.
- **The header is in the directory of the binding,** because the go command rebuilds a package only when a file in its own directory changes. `mattnrandom`, in another directory, does not see a change of the header until its build cache is cleaned, and its test then fails against `Fill`.
- **What the stream covers:** the engine's hand-written tests, `TestEngine_randomblob` in `internal/engine/expression_test.go`; new seeds of `FuzzSQL` and `FuzzSQL_core`; the evaluator's `FuzzExpr` and `TestDifferential`, in which every ninth generated case is a case of `randomblob`, with new kinds in `internal/expr/testdata/reached/TestDifferential.kinds`; and `TestSequences`, `TestPair`, and `FuzzSequence` of the driver check, with a new hand-written sequence "randomblob", where the host of s4ql gives `Fill` and mattn has the fixed `randomblob`.
- **The judging rules** of `internal/sql/stmt/stmttest` know `randomblob`. `ErrRandomLength` is the fourth of `EvaluationKinds`, so the code of a step of the walk is now eight times the number of the step plus the kind. The quirk of `randomblob` is a length that is NULL or below 1, a length above the limit is too long, and the refusals of the length are those above. An expression with `randomblob` counts as computed for each row (`PerRow`), in the walk and in the rules of the engine and of the driver check.
- **A counting host** gives numbered bytes and counts the draws and their bytes. It checks that each row gets its own value and that two calls differ; that a `where` draws once for each row visited, and is no bound of an index; that a subquery draws once, and the select list of an `exists` nothing; that `limit 0` and a refused statement draw nothing; that a statement run twice draws again; that `do update` draws only on a conflict; that a sorted alias shows the value it sorted by; that an update that draws is not replayed; and that an update with NULL for a `NOT NULL` column, whose `where` draws, reads its rows once.
- **The driver.** `TestRandomblob` in `conn_test.go` runs on the host of the simulation: goqite's ids differ for the rows of one update, directly, prepared, in a transaction, and after a replay into an empty cache. It also has the evaluation error and the refusals. A test of `internal/hostopen` runs on the production host: two rows that one update changes get different ids.

### Open

- **Open:** the generated workload of `stmttest` writes no statement with `randomblob`.
- **Open:** no bug of `randomblob` is planted, and its code is not mutation-tested.
- **Open:** `randomblob` in a `default` of an expression, which belongs to that piece of work.
- **Open:** `randomblob` in `values` and in `returning`, which stays refused.
- **Open:** the fixed stream gives every call of one length the same bytes, so a comparison with SQLite cannot tell an expression computed once from one computed for each row, nor a bound of an index from a filter of each row. Only the counting host checks the number of the draws, against s4ql's rule and not against SQLite. A stream that also depends on the number of the call, with the same counter in the C function and in the host of each pair, would compare the draws with SQLite's where both sides draw in one order.
- **Open:** the tests compare exact bytes only through the fixed stream, so they do not detect a host whose bytes are not random. The production host is `crypto/rand`, and only the tests that two calls differ check it.
