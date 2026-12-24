# Randomness

The decisions and notes of the builders of the piece of work "randomness". Markus agreed on 2026-12-02 to the order: after [the select list](select-list.md) come [date functions](date-functions.md), and then a `default` of an expression with `randomblob`. Its first step is `randomblob`, so that goqite's id, `'m_' || lower(hex(randomblob(16)))`, works. goqite is the milestone, not the specification. Markus agreed on 2026-11-24 that random bytes come from the host ([expressions.md](expressions.md)). A `default` of an expression is a piece of work of its own, [default expressions](default-expressions.md). This step refused `randomblob` in a `default`, and it joined there on 2026-12-04.

## randomblob

Built on 2026-12-04 on branch `randomblob`, in the statement pass, the evaluator, the engine, and the driver.

```sql
update goqite set id = 'm_' || lower(hex(randomblob(16)));
select randomblob(16);
```

### What is supported

- **The form.** `randomblob(N)` gives a blob of N bytes. The typed form of the pass is one `ExprCall` of `stmt.FuncRandomblob` with the length as its operand.
- **The length** is an integer expression: a literal from 1, a parameter, an INT or INTEGER column, or arithmetic of them, such as `randomblob(? + 1)`, `randomblob(n * 2)`, and `randomblob(-(-n))`.
- **The places** are those of `strftime`: the `set` of an update, a `where` and its comparisons, on either side, the select list, also of a select without `from`, `do update set` and its `where`, and the `where` of a scalar subquery and of an `exists`. Since 2026-12-04 also the `default` of a column; see [default-expressions.md](default-expressions.md#strftime-and-randomblob-in-a-default).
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
- **In a `default`** it draws at every computation of the default: for each column, each row, and each statement, and for the row that an upsert proposes. An insert that fails at `NOT NULL` or `UNIQUE` has drawn already.
- **In `do update`** it is no part that is computed once before the insert. A part of it without a column and without `randomblob`, such as `? + 1` in `randomblob(? + 1)`, still is, as SQLite factors constant arguments.
- **A subquery is still computed once,** and its calls of `randomblob` are made for the rows that the subquery reads, once. The select list of an `exists` is never computed, so it draws nothing.
- **A result column that `order by` sorts by through its alias** is computed once for each row, and shows the value that it sorted by. The pass refuses an alias that `order by` names twice, so each item has one term.
- **Nothing is drawn** with `limit 0`, by a refused statement, by one with the wrong number of arguments, or by one that fails before a row. Refusals come before any value.
- **The draws are deterministic for a seed.** Their number and their order follow from these rules alone.
- **An update that draws reads its rows once.** An `update` whose `set` or `where` calls `randomblob` reads its rows in SQLite's order, the order of the rule of an update, and is never replayed in another order. It checks `NOT NULL` on each row that it changes, as an update with a value computed for each row does, because a second read of its rows would draw again. Like every update, it evaluates its `where`, and so draws, on every row that it reads before it changes the first, so an update that fails at its first changed row has drawn for every row that it read, where SQLite's one pass draws only up to that row.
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
- `function that s4ql does not have; ...` for every other function, with what to do instead ([text-functions.md](text-functions.md#the-refusals-and-what-they-say-to-write)). It was `function other than lower, hex, or strftime`.
- `wrong number of arguments` for `randomblob()` and `randomblob(1, 2)`, as before.
- **As a blob,** `randomblob(4) || 'x'` is `blob in a concatenation`, and `randomblob(4) + 1` is `blob in arithmetic`.
- **The other places keep their refusals:** `function call` in `values`, and `index on an expression` in an index. A `default` refused it until 2026-12-04, and `returning` until [2026-12-23](writing.md#expressions-in-returning-2026-12-23).

### The tests

Random bytes cannot be compared with SQLite's, so the tests judge `randomblob` in three ways: by its shape against SQLite's own function, exactly with one stream of bytes on both sides, and by counting the draws.

- **SQLite's own `randomblob` is the oracle of the shape:** the type, the length, and the errors, for every kind of length. `TestConn_AddTestRandomblob` in `internal/sqlite` and `TestRegister` in `internal/sqlite/crosscheck/mattnrandom` hold the replacement below to it.
- **One stream on both sides.** `fixedrandom.Fill`, of the package `internal/sqlite/fixedrandom`, gives the bytes of a blob as a pure function of its length: it mixes the length and the number of each chunk of 8 bytes as splitmix64 mixes its state. C code in `internal/sqlite/fixedrandom.h` gives the same bytes as a `randomblob` in place of SQLite's, and `sqlite.Conn.AddTestRandomblob` registers it on the connection of a test. A rule of depguard in `.golangci.yml` keeps `fixedrandom` out of code that is no test, and a rule of forbidigo there does the same for `AddTestRandomblob`, a method of the binding itself, which no rule of imports can reach.
- **mattn's copy of SQLite** gets the function from `internal/sqlite/crosscheck/mattnrandom`, through an automatic extension (`sqlite3_auto_extension`), since mattn's connect hook gives no handle of its connection.
- **The header is in the directory of the binding,** because the go command rebuilds a package only when a file in its own directory changes. `mattnrandom`, in another directory, does not see a change of the header until its build cache is cleaned, and its test then fails against `Fill`.
- **What the stream covers:** the engine's hand-written tests, `TestEngine_randomblob` in `internal/engine/expression_test.go`; new seeds of `FuzzSQL` and `FuzzSQL_core`; the evaluator's `FuzzExpr` and `TestDifferential`, in which every ninth generated case is a case of `randomblob`, with new kinds in `internal/expr/testdata/reached/TestDifferential.kinds`; and `TestSequences`, `TestPair`, and `FuzzSequence` of the driver check, with a new hand-written sequence "randomblob", where the host of s4ql gives `Fill` and mattn has the fixed `randomblob`.
- **The judging rules** of `internal/sql/stmt/stmttest` know `randomblob`. `ErrRandomLength` is the fourth of `EvaluationKinds`, so the code of a step of the walk is now eight times the number of the step plus the kind. The quirk of `randomblob` is a length that is NULL or below 1, a length above the limit is too long, and the refusals of the length are those above. An expression with `randomblob` counts as computed for each row (`PerRow`), in the walk and in the rules of the engine and of the driver check.
- **A counting host** gives numbered bytes and counts the draws and their bytes. It checks that each row gets its own value and that two calls differ; that a `where` draws once for each row visited, and is no bound of an index; that a subquery draws once, and the select list of an `exists` nothing; that `limit 0` and a refused statement draw nothing; that a statement run twice draws again; that `do update` draws only on a conflict; that a sorted alias shows the value it sorted by; that an update that draws is not replayed; and that an update with NULL for a `NOT NULL` column, whose `where` draws, reads its rows once.
- **The driver.** `TestRandomblob` in `conn_test.go` runs on the host of the simulation: goqite's ids differ for the rows of one update, directly, prepared, in a transaction, and after a replay into an empty cache. It also has the evaluation error and the refusals. A test of `internal/hostopen` runs on the production host: two rows that one update changes get different ids.

### Open

- **Open:** the generated workload of `stmttest` writes `randomblob` in the SET of an update and in a plain comparison of a WHERE since 2026-12-08 ([generated-workload.md](generated-workload.md)), and in RETURNING since 2026-12-23, and not in the select list, in DO UPDATE, in a list of IN, or in the WHERE of a subquery.
- **Open:** the code of `randomblob` is not mutation-tested. The engine's simulation plants two bugs of it since 2026-12-08, `randomOnce` and `randomServes`; a `randomblob` computed once for every row, and not before the rows, gives the fixed bytes of the tests all the same, and no generated check sees it ([generated-workload.md](generated-workload.md#planted-bugs-of-the-defaults-and-of-randomblob-2026-12-08)). The counting host of the table tests does.
- **Open:** `randomblob` in `values`, which stays refused.
- **Open:** the tests compare exact bytes only through the fixed stream, so they do not detect a host whose bytes are not random. The production host is `crypto/rand`, and only the tests that two calls differ check it.

### Decided

- **A drawn value never serves the access, also with an index.** For `where b = randomblob(1)` with an index on `b`, SQLite's planner computes the value once and seeks by it, and without the index it computes it for every row. s4ql always computes it for every row and never uses it for access. The spec allows this ("SQLite's plan is not part of the oracle"), and it makes the outcome independent of which indexes exist. Decided by the lead on 2026-12-04, and the product owner was told.
- **The fixed stream stays a pure function of the length.** A stream that depends on the number of the call could not be compared with SQLite in general: the two sides visit rows in different orders (s4ql draws the direction of a scan, evaluates the `where` of every row of an update before it changes one, and tests the conditions of a row in its own order), so the n-th call is often a different call on each side. It could be compared only where both sides draw in one order, such as a statement of one row by its key or a select list over rows that `order by` fixes, which would need a counter for each pair of a test kept in step in the C function and the host. So a comparison with SQLite cannot tell an expression computed once from one computed for each row, nor a bound of an index from a filter of each row; the counting host is the instrument for freshness and the number of the draws, which are s4ql's own rule.

### The review of 2026-12-04, and its fixes

An independent review of pull request #324 found no wrong answer and no broken rule, and showed by an A/B run against `main` that statements without `randomblob` are unchanged. It planted nineteen faults, and five were caught by no test. Each finding, and what was done, on branch `randomblob-fixes`:

- **G1**, an update whose `where` draws never runs into the check of `NOT NULL` on a row that it finds (`perRow := false` in `update.newRow`): a subtest of `TestEngine_randomblob`, "should check NOT NULL on each row that an update whose WHERE draws changes", against SQLite, alone and in a transaction. The planted fault fails it with the internal error of the storage core.
- **G2**, nothing told SQLite's order from the key's for an update that draws (`if o.by != nil {` in `update.run`): "should change the rows of an update that draws in SQLite's order", over a table whose first row in each order fails in another way (`string or blob too big` or `NOT NULL` of `g` by `t_n`, `NOT NULL` of `h` by the key). The planted fault fails it.
- **G3**, `draws` was not tested for a call on the side of a condition with the column (`if random(c.Value) {` in `draws`): "should read the rows of an update that calls randomblob on the side of a condition with the column once", by the counting host: 4 draws, with the error of each statement pinned. With the planted fault the forms that fail in `1 / (n - 4)` are replayed and draw 8, and those that set NULL draw 1, at the early check of `NOT NULL`. The forms with the call as the value of the condition are controls, which the fault does not reach.
- **G4**, no update that draws gave two rows one key: "should fail with SQLite's UNIQUE error where an update that draws gives two rows one key", on a blob key, alone and in a transaction, with the state after a restart. The planted fault (an `upsert` in place of the UNIQUE error in `update.runIn`) fails it.
- **G5**, the refusal of `where randomblob(1) = randomblob(1)` was not pinned: four lines in `TestCheck` of `internal/sql/stmt`, "value compared with a value". The planted fault (`PerRow` in `comparand.hasColumn`) fails all four. The comparison is supported since [comparisons between values](expressions.md#comparisons-between-values), and `TestEngine_values` counts its draws.
- **m1**, the comparison of blobs by their bytes was checked by a unit test only: "should compare drawn blobs with columns, literals, arguments, and other draws by their bytes" compares with SQLite in `where` with every operator, in the select list, and between two draws, over blobs on either side of the drawn one (a prefix, a longer blob, the empty blob, bytes above and below 0x7f). Signed bytes and the length before the content in `compareScalars` each fail it. Its sorts by an alias go through `compareKey`, which the two plants do not touch.
- **m2**, a call nested in others, as in `'m_' || lower(hex(randomblob(4)))`, was held by a unit test and the driver only: "should give each row its own value of a call inside two others", by the counting host. A `Random` that looks one level down fails it.
- **m3**, a query inside a transaction was checked by the driver check only: "should give a query inside a transaction random bytes", against SQLite and by the counting host. An `Env` without random bytes in `Conn.queryIn` fails it.
- **m4**, the rule did not say when the `where` of an update draws: written into the roadmap's rule and above, and pinned by "should compute the WHERE of every row of an update that draws before it changes the first": 5 draws for an update that fails at its first row.
- **m5**, nothing but a convention kept `AddTestRandomblob` out of production code: a rule of forbidigo in `.golangci.yml`, since the method is the binding's own and moving it into a package of its own would make the binding export SQLite's API to it.
- **m6**, `randomblob` is seeded in the simulator of the site: as it should be, nothing to do.
- **m7**, the simulation's workload calls no `randomblob`: stays open, above.
- **m8**, a twin of the removed entry of `equivalent.txt` survives: nothing to do.
