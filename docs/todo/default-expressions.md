# Default expressions

The decisions and notes of the builder of the piece of work "default expressions": `default (expression)` on a column of `create table`, with the expressions that s4ql has today. Built on 2026-12-03 on branch `default-expression`, in the commit format and the storage core, the statement pass, the engine, and the driver. Slice 11 took only `default <literal>` and refused every `default (...)` as `DEFAULT of an expression`. Markus agreed on 2026-12-03 to store the default as a small tree in the commit format and not as SQL text: "sure". `strftime` and `randomblob` are not built and stay refused in a default; they join through [the follow-up](#the-follow-up-for-strftime-and-randomblob).

```sql
create table q (
  id text primary key default ('m_' || lower(hex(x'00ff'))),
  n int not null default (1 + 2),
  s text default ('a' || 'b')
) strict, without rowid;

insert into q (s) values ('x');
```

goqite's table declares `id text primary key default ('m_' || lower(hex(randomblob(16))))`, and its timestamps `default (strftime('%Y-%m-%dT%H:%M:%fZ'))`.

## What is supported

- **A literal alone in the parentheses is the literal,** as slice 11 has it, and no tree: `default (1)`, `default ( - 1 )`, `default (null)`, and `default ('x')`.
- **An expression without a column, a parameter, or a subquery:** literals, `+`, `-`, `*`, `/`, a unary `-`, `||`, `lower`, and `hex`, nested as an expression nests elsewhere. So `default (1 + 1)`, `default (1 + 1.0)` on a `real` column, `default (-1.5 * 2)`, `default ('a' || 'b')`, `default (lower('A'))`, `default (hex(x'00ff'))`, `default (-(1 + 2))`, and `default ((1 + 2))`.
- **On every column,** the primary key among them: `id text primary key default ('m_' || lower(hex(x'00ff')))`.
- **A default that fails only when it is computed** is accepted at `create table`: `default (1 / (1 - 1))` and `default (9223372036854775807 + 1)`. The insert that leaves the column out fails; see [the rules](#the-rules-decided).
- **An `insert` that leaves the column out** computes the default and stores its value, also as the key, also for the row that an upsert proposes, where `excluded.c` reads it, and `returning` gives it. A NULL that the statement gives stays NULL.
- **A second instance, and an instance after a restart on its cache,** have only the tree, and compute the same values from it.

## What SQLite gives, and s4ql with it

- **A default that is not constant.** A default with a column name, a parameter, or a subquery, `exists` among them, gives SQLite's `default value of column [v] is not constant`, with the code 1: `default (k)`, `default (?)`, `default (nosuch + 1)`, `default (lower(k))`, `default ((select k from e))`, and `default (exists (select * from e))`. The statement pass marks such a default `Default.NotConstant`, and `CreateTable.ColumnsError` gives the error, since SQLite gives it only on a database without a table of the name.
- **Its place.** It comes after `table t already exists` and `there is already an index named t`, and in the order of the text with `duplicate column name`: of the two, the first in the text wins.
- **`if not exists` on a table that exists** gives nothing, as SQLite reads no column then. The parameters of such a default are still counted (`Default.Parameters`), so the statement takes its arguments, and SQLite binds them: an argument longer than the length limit gives `string or blob too big`, also in s4ql. It is the only `create table` that reaches its arguments, since every other one with a parameter fails when SQLite prepares it.
- **A syntax error** is SQLite's: `default ()`, `default (1 +)`, and `default (select 1)`, which needs a second pair of parentheses to be a subquery.

## What is refused

Each with s4ql's `not supported` error, by a name of its own. The names are rows of the vocabulary table in [the README of the statement pass](../../internal/sql/stmt/README.md#not-supported). SQLite takes each of these declarations.

- A default whose type is not its column's, such as `v real default (1 + 1)` and `v int default ('x')`: `DEFAULT of another type than its column`, at the opening parenthesis.
- An expression of more than 10,000 literals, operators, and calls (`stmt.MaxDefaultNodes`, the format's bound): `DEFAULT of more than 10,000 literals, operators, and calls`.
- An expression that is more than 100 literals, operators, and calls deep (`stmt.MaxDefaultDepth`, which is the format's `format.MaxExpressionDepth`): `DEFAULT deeper than 100`. A literal is 1 deep and an operator or a call one deeper than its deepest operand, so a sum of 100 terms is the deepest. SQLite takes 1,000. The bound is for the browser: `make test-browser` showed that reading a tree of 801 nodes of depth overflows the call stack of WebAssembly in headless Chromium (`RangeError: Maximum call stack size exceeded`, which ends the program), and that one of 701 does not. With the format's first bound of 1,000, a `create table` typed into the simulator could have ended its engine.
- A function that s4ql does not have, so `upper(...)` and every other: `function other than lower, hex, strftime, or randomblob`.
- A function that expressions have and that `defaultFunctions` does not list: `function that a DEFAULT does not take`. `strftime` and `randomblob` are refused so, since the pieces of work [date functions](date-functions.md) and [randomness](randomness.md) gave them to expressions and no decision has put them among the functions of a default.
- `current_timestamp`, `current_date`, and `current_time`, alone or as an operand: `current date or time`.
- A comparison, such as `default (1 = 1)`: `comparison in a DEFAULT`. `and`: `AND in a DEFAULT`. `or`: `OR in a DEFAULT`. `is null` and `is not null`: `IS`. `not`, so also `not exists`: `NOT operator`.
- What an expression refuses anywhere keeps its name: `parentheses` for `((1))`, `+ sign`, `hex literal`, `division by zero` for a literal zero as the divisor, `string in arithmetic`, `number in a concatenation`, `number as an argument`, `numbered parameter`, `named parameter`, and `subquery` for a subquery as an operand.
- A second DEFAULT of the column, also after one in parentheses: `second DEFAULT`. A default on a generated column: `generated column`.

## The rules decided

- **The type at `create table`.** `stmt.TypeOf` reads the type of the expression from its text: an integer for arithmetic of integers, a real where an operand is a real, and text for `||`, `lower`, and `hex`. A default of another type than its column is refused, as slice 11 refuses such a literal: SQLite takes the declaration and converts or refuses the value at each insert, which s4ql, by its exact types, could never store. No expression gives a blob today, so a `blob` column takes only a literal.
- **The format.** The commit object holds the default as a tree, `Column.default`, and never its text; [storage-formats.md](storage-formats.md) has the tree, its bounds, and the rule that a stored operator or function never changes its meaning.
- **Replay never computes a default.** The rows of a commit object hold every value, also one that an insert computed.
- **How the cache keeps the tree.** The core declares it in the statement of the cache's table as `default (abs(-9223372036854775808) || x'<hex>')`, where the hex is the lower-case form of the bytes that `format.MarshalExpression` gives for the tree. So the cache holds the tree itself, and it is there exactly as long as the table is. SQLite can never compute that expression, since its `abs` raises `integer overflow` for the smallest integer, and never needs to, since every row that the cache writes names every column. A function of the cache's own could not stand there: SQLite compiles the default of each `not null` column into every `insert or replace`, so it must find every function, and a function cannot be registered in every build that the cache runs on.
- **The cache's layout is version 5.** A cache of version 4 is refused, with no upgrade.
- **The length limit counts the cache's statement,** and the hex form of a tree is longer than its SQL text. So a table that SQLite takes under a lowered limit can be refused as `the table t, whose statement in the cache is longer than the length limit`, as slice 11 decided for a literal.
- **What `create table` writes.** The engine writes the tree through two tables in `internal/engine/default.go`, `storedOperators` and `storedFunctions`, with one line for each value of the format's enumerations. `defaultExpression` reads a tree back for the evaluator.
- **When a default is computed.** An insert computes the default of each column that it leaves out once for each row, when the row is built, with the evaluator that computes every other expression (`bindExpression`), under the length limit.
- **The order of an insert that computes a default:**
  1. Its errors of names and counts, and the lengths of the values that it gives, as before.
  2. "Not supported" for a value of another type than its column, before anything is computed, by the rule of [refusals.md](refusals.md).
  3. The defaults, in the order of the table: s4ql's evaluation error, or SQLite's `string or blob too big` for a text over the length limit.
  4. `NOT NULL constraint failed`.
  5. The length of the record.
  6. `UNIQUE constraint failed`.
- **The reason for that order.** SQLite computes the values of a row before it checks them, so its `string or blob too big` for a default comes before `NOT NULL`, the key, `do nothing`, and `do update`. Measured with SQLite 3.54.1 under a length limit.
- **What the order changes.** For an insert that computes a default, the refusal of a type now comes before `NOT NULL constraint failed`, as it already does for an upsert with `do update`. An insert that computes no default keeps its order, `NOT NULL` and then the types.
- **An upsert with `do update`** computes the defaults after the types of the proposed row and before the parts of `do update`.
- **In a read-only transaction** nothing is computed, and `attempt to write a readonly database` comes.
- **What cannot be judged until it is computed.** An integer overflow, a division by a zero that is no literal, and a real result that is not finite give s4ql's evaluation error, as an `engine.DefaultError` with `Table`, `Column`, and `Err`, an `*expr.Error`. Its message is such as `s4ql: integer overflow in + in the DEFAULT of the column t.v`. It is the message of the evaluator with the column in the place of the offset, so it names the operator, or the function, and the column and no offset, since the expression is in no text of the statement that fails. It matches `ErrEvaluation` and its kind, `ErrOverflow`, `ErrDivisionByZero`, or `ErrNotFinite`, with `errors.Is`, also through the driver (`errors.go` of the root package).
- **A tree never gives NULL.** It gives a value of the type of its column, or it fails.
- **Once for each row.** "Once per row" and "once per statement" are the same today, since an insert has one row and no function is non-deterministic. `insert.compute` evaluates inside its loop over the rows, which is what `strftime`, with the statement's one clock value, and `randomblob`, with new bytes for each call and row, will need.
- **Telemetry.** Nothing new.

## Differences from SQLite

- **SQLite computes what s4ql fails.** `default (9223372036854775807 + 1)` on an `int` column gives `cannot store REAL value in INT column t.v` in SQLite, `default (1 / (1 - 1))` stores NULL or gives `NOT NULL constraint failed`, and `default (1e308 * 10.0)` stores an infinity. s4ql gives its evaluation error for each, as everywhere.
- **A refusal of s4ql's own stays** where SQLite would say "not constant": a numbered parameter, `t.k`, a subquery as an operand, and a column in a second pair of parentheses keep the names above.
- **A syntax error after a default that is not constant.** SQLite gives "not constant" also where a syntax error follows later in the text, and s4ql gives the syntax error. This is the known gap that `duplicate column name` has.

## How it is checked

- **The format:** round trips of every kind of node, operator, and function, the refusals of a reader, and trees at each bound, in `internal/format`; both fuzz tests of the format write and read trees.
- **The core:** `TestTx_CreateTable_defaults`, `TestOpen_cache_defaults`, and `TestDefaultSQL`: tables of trees through a commit, a close and an open, and a replay into an empty cache, the exact statement of the cache, and SQLite failing where it would compute the default.
- **The statement pass:** the cases "DEFAULT in parentheses" of `TestCheck`, each checked against SQLite, and `TestTypeOf`, `TestDefault_Present`, `TestCreateTable_ColumnsError`, and `TestRecognize_defaultFunctions`.
- **The engine:** `TestEngine_defaultExpressions` in `internal/engine/defaults_test.go` runs each kind of expression against SQLite: the trees in the log, the values after a replay and a restart, an upsert, a default of the key, `returning`, the error of a default that is not constant, the refusals, the evaluation errors, the order of the errors, a default of 10,000 nodes, the most that the pass and the format take, with one of 10,001 refused, and a default that is 100 nodes deep, with one of 101 refused.
- **The generated check:** `TestDifferential_defaults` in `internal/engine/defaults_test.go` draws, for each of 400 seeds, a table of two to five columns of every type and nullability with defaults of the grammar on any of them, the key among them, and inserts that leave each column out, give it, or give it NULL, upserts with DO NOTHING and with DO UPDATE that set columns to `excluded` ones and to arithmetic or `||` of them, and `returning *`, with a restart on the cache and a replay into an empty cache between them. The engine's pair judges every call, half of the seeds under the lowered length limit. What it must reach is in `testdata/reached/TestDifferential_defaults.kinds`. It takes about 7 seconds; `-defaultseeds 4000` runs it larger, and `-defaultseed` replays a seed.
- **The vectors of the stored meanings:** `testdata/default-vectors.txt` of `internal/engine` holds 6,000 trees of the format with the value or the error of each, which `TestDefault_vectors` computes, and `TestDefault_vectorsOfSQLite` draws from fixed seeds and checks against SQLite. The file's rule is in [storage-formats.md](storage-formats.md).
- **The stored meanings:** `TestDefault_meanings` in `internal/engine/default_internal_test.go` computes trees that are built from the numbers of the enumerations, and pins the value or the error of each operator and each function at its edges: the division of integers toward zero, the overflows, the reals that are not finite, the ASCII letters of `lower`, the upper-case digits of `hex`, and a text at and over the length limit. It fails when a value of an enumeration has no line. A change of a line there is a change of a stored meaning. `TestDefault_bound` holds `stmt.MaxDefaultNodes` to `format.MaxExpressionNodes`.
- **The driver:** three subtests of `TestDefaults` in `conn_test.go`.
- **The rule of the pairs** is in `stmttest`, for both pairs: `ComputedTypeRule` is the refusal of a type, also where the row gives NULL to a column that does not take it; `DefaultFailure` is the first default that fails, in the order of the table, from SQLite's own results of the operands; `DefaultMessage` is the message of its error; and `DefaultExpression` reads a default from the text that SQLite keeps, with its comments.
- **The engine's pair** judges an insert that computes a default by `pair.checkDefault`, which `TestPair_defaults` pins. Where the rule says that a default fails with an evaluation error, `stmttest.JustifyDefault` requires SQLite to agree: it reads the text of the default as the pass does, and computes it to a value that s4ql refuses, NULL or a real for a tree of integers and NULL for a division by zero. The driver's pair asks the same. `FuzzSQL` has two tables with such defaults in its set-up, and seeds for each form.
- **The driver's pair,** in `internal/sqlite/crosscheck/drivercheck`, judges it by its own `pair.checkDefault`, before every other rule of an insert, also for the statements of a text of several and for the runs of a prepared statement. Where the rule decides, the call is excused as `an insert that computes a default, checked against s4ql's rule` and not run in SQLite. A subtest of `TestPair` pins it, and the sequence "a default that is an expression" is a seed of `TestSequences` and `FuzzSequence`.

## The follow-up for `strftime` and `randomblob`

`strftime` of the current time is in the statement pass and in the evaluator since the piece of work [date functions](date-functions.md), which landed while this one was built, and the pass refuses it in a default as `function that a DEFAULT does not take`. `randomblob` is in neither, so the function itself is another piece of work. To take either in a default, the follow-up touches exactly these:

1. A new value of `Function`, with its comment, in `proto/s4ql/v1/commit.proto`, and `make generate`. For `strftime` the comment says which of SQLite's specifiers the value stands for, since a specifier that a later SQLite adds would change what a stored format gives.
2. One line in `functions`, the table of signatures in `internal/format/check.go`. `randomblob` needs a blob as the type of its result, which the table has.
3. One line in `storedFunctions` of `internal/engine/default.go`.
4. One entry in `defaultFunctions` of `internal/sql/stmt/recognize.go`, and a case in `stmt.TypeOf`.
5. The test helpers that write a tree as text: `engine.TreeText` in `internal/engine/memory_internal_test.go` and `treeOf` in `internal/engine/differential_test.go`.
6. Its tests: its lines in `TestDefault_meanings`, which fails until the new value has one, and the pin of the list in `TestRecognize_defaultFunctions`.

The statement's clock is at hand already: an insert holds `now`, the clock of its statement, and `insert.compute` gives it to `bindExpression`, as every other expression of the statement gets it, so a default and the parts of a DO UPDATE of one statement read the same time. The host's randomness will be handed over the same way when `randomblob` exists.

What the two functions need beyond a line in each table, found in the review of this work:

- **The first test: once for each row.** `insert.compute` computes a default for each row, and no test can tell that from the planted fault F10 of the review of 2026-12-04, the default computed once for each statement and kept for every row, since an insert has one row and a default is deterministic. The follow-up's first test plants F10 and fails with it: two rows of one statement with `randomblob` in a default must differ, and so must two statements' rows with `strftime`, whose time is that of each statement. `strftime` alone cannot tell F10 apart, since every row of a statement reads one time, so the test needs `randomblob`, or an insert of several rows when that comes first.
- **NULL.** A tree never gives NULL today, and `insert.compute` makes a NULL an internal error. `strftime` gives NULL for a specifier that it does not know, so a default of `strftime('%Q')` would give NULL at every insert. The step either refuses such a format when the table is created, which it can since the format is a literal, or lets the NULL into the row, where NOT NULL judges it.
- **An evaluation error of the clock.** A time outside the range of SQLite's date functions is an evaluation error of `strftime`, which a default would give as a `DefaultError` at the insert.
- **The number of arguments.** `defaultExpression` in the engine takes exactly one argument for a call, and `signature` in the format one list of arguments. The pass's form of `strftime` has one operand, the format, with or without `'now'` in the text, and `randomblob(16)` has one, so neither needs more.
- **The judgement of the pairs.** `stmttest.DefaultFailure`, the state that the pairs compare, and the rows after an insert all rest on what SQLite computes for the same expression. For `strftime` the pairs give SQLite the time of s4ql through `internal/sqlite/clockvfs`, so a default of it compares exactly, once the walk of `stmttest.ConstantFailure` knows the function. A random value differs by construction, so `randomblob` needs a judgement of its own: its length and its type, and that two rows differ.
- **Three places hold the types of a function** and must agree: `functions` in the format, `stmt.TypeOf`, and the evaluator's check.
- **`defaultFunctions` and `storedFunctions` are in two packages.** A function in the first and not in the second is an internal error at `create table`. `TestStoredDefault` holds every function of the second to the first, and nothing holds the first to the second, since the list of the pass is not exported.

## Open

- **A prepared statement whose runs are refused by turns.** The driver's pair decides an insert that computes a default only where every run fails by the rule. A call whose first run is refused for a type before NOT NULL and whose second run succeeds goes to the other rules, which expect NOT NULL first. The same gap is recorded for upserts in [upserts.md](upserts.md).
- **A default whose walk SQLite refuses,** such as one of 200 operands, each a variable of the walk: the pairs judge its refusals and nothing more, counted in the engine's pair as `exact write errors: loose, a walk that SQLite refuses`.
- **The declaration in the state of the engine's pair is read by s4ql's own pass on both sides:** from the tree on the one, and from SQLite's text of the default on the other. A wrong reading of the text would show only at an insert that leaves the column out, which compares the value with SQLite's.
- **No test can judge "once per row"** until an insert has several rows or a function is non-deterministic; see the first test of the follow-up above.
- **The workload of `stmttest` writes no default that is an expression,** so `TestDifferential` and `TestSimulation` run none, and the simulations have no planted bug of one. `TestDifferential_defaults` is a generated check of its own, and is not in the nightly.
- **The excuse of the pairs compares values,** so a misreading of a default that only changes which error comes first, where SQLite computes both readings to NULL, is not found by `stmttest.JustifyDefault`. No test fails when the call of it is taken out of a pair, since a misreading cannot be planted without changing the pass; mutation testing is where that shows.
- **`engine.ComputeDefault`, which computes the vectors, repeats the steps of `insert.compute`** in the tests, so a change of those steps, such as the limit that they pass, shows in `TestDifferential_defaults` and the hand-written tests, and not in the vectors.
- **Mutation testing** has not run over this work.

## The review of 2026-12-04, and the round after it

An independent review of the pull request found no wrong answer, no broken rule, and no hole in the format, and four gaps in the tests and nine minor points. What was done with each:

- **The meanings were pinned by example** (gap 1): three changed meanings of the evaluator passed every test of defaults. The vectors close it. M1 (the right operand computed first) fails 297 vectors, M2 (a product equal to the smallest integer taken for an overflow) 14, and M5 (`lower` of a text exactly as long as the limit allowed) 8.
- **No generated check wrote a default that is an expression** (gap 2): `TestDifferential_defaults` does now. The review's own evaluator is not kept: the pair judges a failing default from SQLite's results of its operators, apart from the engine, and the vectors pin the evaluator's meanings. With the defaults computed in the reverse order of the table, with them computed after the parts of DO UPDATE, or with M1, the run fails ten seeds and stops there; with the defaults computed under twice the limit, two seeds fail, by NOT NULL where SQLite gives `string or blob too big`. M2 needs an exact product that random trees do not draw, which the vectors have.
- **"Once for each row"** (gap 3) cannot be judged yet, and is the first test of the follow-up above, with F10.
- **The pairs excused a default that s4ql's own reading says fails** (gap 4): both now require SQLite to agree, by `stmttest.JustifyDefault`. With the operands of a subtraction swapped in the pass's reading of a default, `TestPair_defaults` and the driver's `TestPair` fail, where they passed before.
- **A syntax error after a default that is not constant** stays as the known gap above.
- **The comment on `Operator` and `Function`** in `commit.proto` now says that `string or blob too big` is SQLite's own error, under the limit of the instance that computes it.
- **The reader takes encodings that the writer never writes:** decided by the format's rule, which promises no canonical bytes; see [storage-formats.md](storage-formats.md).
- **`checkKnown` walked before the depth was checked:** it now stops at the format's limit of nesting, 300 messages, and `MarshalExpression` says that its tree is one that `CheckCreateTable` took, which bounds its depth.
- **A replay under a lower limit than the writer's says that the log is broken:** this is the error of any statement whose cache's text is over the limit at replay, since slice 11, and stays.
- **`parseDefault` compares the bytes written again:** loud if the marshalling ever changes, so it stays.
- **The path of a refusal of a tree 101 deep** was its whole path, about 2.5 KB: it is now its first and last eight steps, and the number between.
- **The old default in field 4 is refused "as newer"**, and **the count of arguments comes before "not constant"**: no action, as the review says.
- **The cache's encoding** stays: the tree in the table's own `create table`.
