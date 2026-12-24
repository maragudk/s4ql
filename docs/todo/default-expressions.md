# Default expressions

The decisions and notes of the builder of the piece of work "default expressions": `default (expression)` on a column of `create table`, with the expressions that s4ql has today. Built on 2026-12-03 on branch `default-expression`, in the commit format and the storage core, the statement pass, the engine, and the driver. Slice 11 took only `default <literal>` and refused every `default (...)` as `DEFAULT of an expression`. Markus agreed on 2026-12-03 to store the default as a small tree in the commit format and not as SQL text: "sure". The first step refused `strftime` and `randomblob` in a default. They joined on 2026-12-04, in a step with [a section of its own](#strftime-and-randomblob-in-a-default), and the other functions of [the current time](expressions.md#the-current-time) on 2026-12-23.

```sql
create table q (
  id text primary key default ('m_' || lower(hex(x'00ff'))),
  n int not null default (1 + 2),
  s text default ('a' || 'b')
) strict, without rowid;

insert into q (s) values ('x');
```

goqite's table declares `id text primary key default ('m_' || lower(hex(randomblob(16))))`, and its timestamps `default (strftime('%Y-%m-%dT%H:%M:%fZ'))`. Both work since the second step.

## What is supported

- **A literal alone in the parentheses is the literal,** as slice 11 has it, and no tree: `default (1)`, `default ( - 1 )`, `default (null)`, and `default ('x')`.
- **An expression without a column, a parameter, or a subquery:** literals, `+`, `-`, `*`, `/`, a unary `-`, `||`, `lower`, and `hex`, nested as an expression nests elsewhere. So `default (1 + 1)`, `default (1 + 1.0)` on a `real` column, `default (-1.5 * 2)`, `default ('a' || 'b')`, `default (lower('A'))`, `default (hex(x'00ff'))`, `default (-(1 + 2))`, and `default ((1 + 2))`. Since the second step, also `strftime` and `randomblob`, and since 2026-12-23 `date()`, `time()`, `datetime()`, `unixepoch()`, `julianday()`, and `current_timestamp`, `current_date`, and `current_time`, which need no parentheses, and `case` and [its functions](expressions.md#case-coalesce-ifnull-nullif-and-iif). Since 2026-12-24, also [the other text functions and `cast`](text-functions.md#more-functions-and-cast).
- **On every column,** the primary key among them: `id text primary key default ('m_' || lower(hex(x'00ff')))`.
- **A default that fails only when it is computed** is accepted at `create table`: `default (1 / (1 - 1))` and `default (9223372036854775807 + 1)`. The insert that leaves the column out fails; see [the rules](#the-rules-decided).
- **An `insert` that leaves the column out** computes the default and stores its value, also as the key, also for the row that an upsert proposes, where `excluded.c` reads it, and `returning` gives it. A NULL that the statement gives stays NULL.
- **A second instance, and an instance after a restart on its cache,** have only the tree, and compute the same values from it.

## What SQLite gives, and s4ql with it

- **A default that is not constant.** A default with a column name, a parameter, or a subquery, `exists` among them, gives SQLite's `default value of column [v] is not constant`, with the code 1: `default (k)`, `default (?)`, `default (nosuch + 1)`, `default (lower(k))`, `default ((select k from e))`, and `default (exists (select * from e))`. The statement pass marks such a default `Default.NotConstant`, and `CreateTable.ColumnsError` gives the error, since SQLite gives it only on a database without a table of the name.
- **Its place.** It comes after `table t already exists` and `there is already an index named t`, and in the order of the text with `duplicate column name`: of the two, the first in the text wins.
- **`if not exists` on a table that exists** gives nothing, as SQLite reads no column then. The parameters of such a default are still counted (`Default.Parameters`), so the statement takes its arguments, and SQLite binds them: an argument longer than the length limit gives `string or blob too big`, also in s4ql. It is the only `create table` that reaches its arguments, since every other one with a parameter fails when SQLite prepares it.
- **A syntax error** is SQLite's: `default ()`, `default (1 +)`, and `default (select 1)`, which needs a second pair of parentheses to be a subquery.
- **An expression deeper than SQLite's limit of 1,000** gives SQLite's `Expression tree is too large (maximum depth 1000)` while it parses, and s4ql's `expression deeper than SQLite's limit`, by the pass's rule for an error that SQLite raises in a grammar action, as in SET. A sum `1 + 1 + ...` takes 999 `+`, and 998 after a negative literal. No default is refused for a depth that SQLite takes; see [the depth of a default](#the-depth-of-a-default-is-sqlites).

## What is refused

Each with s4ql's `not supported` error, by a name of its own. The names are rows of the vocabulary table in [the README of the statement pass](../../internal/sql/stmt/README.md#not-supported). SQLite takes each of these declarations.

- A default whose type is not its column's, such as `v real default (1 + 1)` and `v int default ('x')`: `DEFAULT of another type than its column`, at the opening parenthesis.
- An expression of more than 10,000 literals, operators, and calls (`stmt.MaxDefaultNodes`, the format's bound): `DEFAULT of more than 10,000 literals, operators, and calls`.
- A function that s4ql does not have, such as `quote(...)`: `function that s4ql does not have; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT`.
- A function that expressions have and that `defaultFunctions` does not list: `function that a DEFAULT does not take`. No statement gets this message today, since the list holds every function of the pass. It waits for the next function that expressions get before a decision puts it among the functions of a default, and `TestRecognize_defaultFunctions` reaches it by taking `hex` out of the list.
- A comparison, such as `default (1 = 1)`: `comparison in a DEFAULT`. `and`: `AND in a DEFAULT`. `or`: `OR in a DEFAULT`. `is null` and `is not null`: `IS`. `not`, so also `not exists`: `NOT operator`.
- What an expression refuses anywhere keeps its name: `parentheses` for `((1))`, `+ sign`, `hex literal`, `division by zero` for a literal zero as the divisor, `string in arithmetic`, `number in a concatenation`, `number as an argument`, `numbered parameter`, `named parameter`, and `subquery` for a subquery as an operand.
- A second DEFAULT of the column, also after one in parentheses: `second DEFAULT`. A default on a generated column: `generated column`.

## The rules decided

- **The type at `create table`.** `stmt.TypeOf` reads the type of the expression from its text: an integer for arithmetic of integers, a real where an operand is a real, text for `||`, `lower`, `hex`, `strftime`, `date`, `time`, and `datetime`, an integer for `unixepoch`, a real for `julianday`, and a blob for `randomblob`. The later functions have the types that [text-functions.md](text-functions.md#decisions) gives. A default of another type than its column is refused, as slice 11 refuses such a literal: SQLite takes the declaration and converts or refuses the value at each insert, which s4ql, by its exact types, could never store. A blob comes from a literal, `randomblob`, `cast(... as blob)`, or `substr` of a blob.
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
- **A tree gives a value of the type of its column, or NULL, or it fails.** Only `strftime` makes a NULL; [the second step](#the-rules-of-the-two-functions) has the rule. Before it, no tree gave NULL.
- **Once for each row.** Each row of an insert draws its own `randomblob`, and all see the statement's one clock value. See [F10](#once-for-each-row-f10).
- **Telemetry.** Nothing new.

## Differences from SQLite

- **SQLite computes what s4ql fails.** `default (9223372036854775807 + 1)` on an `int` column gives `cannot store REAL value in INT column t.v` in SQLite, `default (1 / (1 - 1))` stores NULL or gives `NOT NULL constraint failed`, and `default (1e308 * 10.0)` stores an infinity. s4ql gives its evaluation error for each, as everywhere.
- **A refusal of s4ql's own stays** where SQLite would say "not constant": a numbered parameter, `t.k`, a subquery as an operand, and a column in a second pair of parentheses keep the names above.
- **A syntax error after a default that is not constant.** SQLite gives "not constant" also where a syntax error follows later in the text, and s4ql gives the syntax error. This is the known gap that `duplicate column name` has.

## How it is checked

- **The format:** round trips of every kind of node, operator, and function, the refusals of a reader, and trees at each bound, in `internal/format`; both fuzz tests of the format write and read trees.
- **The core:** `TestTx_CreateTable_defaults`, `TestOpen_cache_defaults`, and `TestDefaultSQL`: tables of trees through a commit, a close and an open, and a replay into an empty cache, the exact statement of the cache, and SQLite failing where it would compute the default.
- **The statement pass:** the cases "DEFAULT in parentheses" of `TestCheck`, each checked against SQLite, and `TestTypeOf`, `TestDefault_Present`, `TestCreateTable_ColumnsError`, and `TestRecognize_defaultFunctions`.
- **The engine:** `TestEngine_defaultExpressions` in `internal/engine/defaults_test.go` runs each kind of expression against SQLite: the trees in the log, the values after a replay and a restart, an upsert, a default of the key, `returning`, the error of a default that is not constant, the refusals, the evaluation errors, the order of the errors, a default of 10,000 nodes, the most that the pass and the format take, with one of 10,001 refused, and a default as deep as SQLite allows, 1,000 nodes, with one a node deeper refused, as SQLite refuses it.
- **The generated check:** `TestDifferential_defaults` in `internal/engine/defaults_test.go` draws, for each of 400 seeds, a table of two to five columns of every type and nullability with defaults of the grammar on any of them, the key among them, and inserts that leave each column out, give it, or give it NULL, upserts with DO NOTHING and with DO UPDATE that set columns to `excluded` ones and to arithmetic or `||` of them, and `returning *`, with a restart on the cache and a replay into an empty cache between them. The engine's pair judges every call, half of the seeds under the lowered length limit. What it must reach is in `testdata/reached/TestDifferential_defaults.kinds`. It takes about 7 seconds; `-defaultseeds 4000` runs it larger, and `-defaultseed` replays a seed.
- **The vectors of the stored meanings:** `testdata/default-vectors.txt` of `internal/engine` holds trees of the format with the value or the error of each, 6,000 of the operators, `lower`, and `hex`, 2,176 of `strftime` and `randomblob`, and 122 of the other functions of the current time, which `TestDefault_vectors` computes, and `TestDefault_vectorsOfSQLite` draws from fixed seeds and checks against SQLite. The file's rule is in [storage-formats.md](storage-formats.md).
- **The stored meanings:** `TestDefault_meanings` in `internal/engine/default_internal_test.go` computes trees that are built from the numbers of the enumerations, and pins the value or the error of each operator and each function at its edges: the division of integers toward zero, the overflows, the reals that are not finite, the ASCII letters of `lower`, the upper-case digits of `hex`, and a text at and over the length limit. It fails when a value of an enumeration has no line. A change of a line there is a change of a stored meaning. `TestDefault_bound` holds `stmt.MaxDefaultNodes` to `format.MaxExpressionNodes`.
- **The driver:** three subtests of `TestDefaults` in `conn_test.go`.
- **The rule of the pairs** is in `stmttest`, for both pairs: `ComputedTypeRule` is the refusal of a type, also where the row gives NULL to a column that does not take it; `DefaultFailure` is the first default that fails, in the order of the table, from SQLite's own results of the operands; `DefaultMessage` is the message of its error; and `DefaultExpression` reads a default from the text that SQLite keeps, with its comments.
- **The engine's pair** judges an insert that computes a default by `pair.checkDefault`, which `TestPair_defaults` pins. Where the rule says that a default fails with an evaluation error, `stmttest.JustifyDefault` requires SQLite to agree: it reads the text of the default as the pass does, and computes it to a value that s4ql refuses, NULL or a real for a tree of integers and NULL for a division by zero. The driver's pair asks the same. `FuzzSQL` has two tables with such defaults in its set-up, and seeds for each form.
- **The driver's pair,** in `internal/sqlite/crosscheck/drivercheck`, judges it by its own `pair.checkDefault`, before every other rule of an insert, also for the statements of a text of several and for the runs of a prepared statement. Where the rule decides, the call is excused as `an insert that computes a default, checked against s4ql's rule` and not run in SQLite. A subtest of `TestPair` pins it, and the sequence "a default that is an expression" is a seed of `TestSequences` and `FuzzSequence`.

## `strftime` and `randomblob` in a default

Built on 2026-12-04 on branch `default-functions`, in the commit format, the statement pass, the evaluator, and the engine, with tests in the storage core and the driver. A default now calls `strftime` and `randomblob`, so the four defaults of goqite's table work as goqite declares them:

```sql
create table goqite (
  id text primary key default ('m_' || lower(hex(randomblob(16)))),
  created text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  updated text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  queue text not null,
  body blob not null,
  timeout text not null default (strftime('%Y-%m-%dT%H:%M:%fZ')),
  received integer not null default 0,
  priority integer not null default 0
) strict, without rowid;
```

goqite's own table is `strict` only, and `without rowid` stays s4ql's requirement.

### The forms that a default takes

- **`strftime(format)` and `strftime(format, 'now')`,** which are the same call, as [date functions](date-functions.md) has them. The format is any text expression of a default: a literal, `||`, `lower`, `hex`, or `strftime`, as in `default (strftime('%Y' || strftime('%m')))`. A call is text, so `default (hex(strftime('%s')))` works too.
- **`randomblob(N)`,** as [randomness](randomness.md) has it. The length is an integer expression of a default: a literal from 1, or arithmetic, as in `default (randomblob(8 * 2))`. A call is a blob, so a `blob` column takes it, and a `text` column takes `hex` of it.
- **An expression that calls `randomblob` is never a constant,** in a default as elsewhere. [The rules](#the-rules-of-the-two-functions) say when a default reads the clock and when it draws.
- **A default that fails or gives NULL only when it is computed** is accepted at `create table`: `default (randomblob(1 - 2))`, `default (randomblob(9223372036854775807 + 1))`, and `not null default (strftime('%Q'))`.
- **A column or a parameter** as the format or the length still gives SQLite's `default value of column [v] is not constant`: `default (strftime(k))` and `default (randomblob(?))`.

### The refusals of the two functions

Each with s4ql's `not supported` error when the table is created, by the name that it has outside a default.

- Every other function, such as `quote('a')`: `function that s4ql does not have; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT`.
- `strftime` with a time value other than `'now'`, such as `strftime('%Y', '2026-01-01')`: `time value other than 'now'`. With a modifier, such as `strftime('%Y', 'now', 'utc')`: `modifier of a date and time function`. Both hold for `date` and the others too, and each message says what to write instead. Without a format: `strftime without a format`.
- `timediff('now', 'now')`: `timediff`.
- `random()`: `random other than randomblob`.
- A literal length below 1, such as `randomblob(0)` and `randomblob(-16)`: `length of randomblob below 1`. Text or NULL as the length: `text as the length of randomblob` and `NULL as the length of randomblob`.
- A real as the length, also from arithmetic, such as `randomblob(1.5)` and `randomblob(1 + 0.5)`: `real as the length of randomblob`. Outside a default the evaluator refuses a real from arithmetic when it checks the expression. A default must be refused when its table is created and not at an insert, so the pass refuses it there itself, in `realLength` of `recognize.go`.
- A call where its type does not fit: `'m_' || randomblob(4)` is `blob in a concatenation`, `lower(randomblob(4))` and `strftime(randomblob(4))` are `blob as an argument`, `strftime(1)` is `number as an argument`, and `strftime('%s') + 1` is `text in arithmetic`. `strftime` on a `blob` column and `randomblob` on a `text` column are `DEFAULT of another type than its column`.
- A comparison, `and`, `or`, `is`, and `not` stay refused [as above](#what-is-refused).

### The rules of the two functions

- **The format.** `Function` has `FUNCTION_STRFTIME = 3` and `FUNCTION_RANDOMBLOB = 4`, each of one argument. `strftime(f)` and `strftime(f, 'now')` are stored as the same call. [storage-formats.md](storage-formats.md) has what each value means.
- **NULL.** The type of a tree is that of its values other than NULL. `strftime` makes a NULL for a format with a specifier that SQLite 3.54.1 does not have, such as `%Q`, or with a `%` at its end; `unicode` for the empty text; `substr` for the empty blob; and a `case` or its functions where they take one. `||`, `lower`, and `strftime` of NULL give NULL, and `hex` of NULL gives the empty text, as in SQLite.
- **A NULL from a default is stored as any other NULL.** `insert.compute` puts it into the row, and the NOT NULL check of the row judges it: a column that takes NULL stores it, and one that does not gives `NOT NULL constraint failed`. The pass does not refuse such a format when the table is created, since the format need not be a literal: `strftime(lower('%Y'))` reads `%y`, which gives NULL.
- **When a default is computed.** For each row, when the row is built. The rule is in [the roadmap](../roadmap.md#order-of-rows-and-expressions).
- **The instant.** `strftime` in a default sees the one instant of its statement. The statement's own calls of `strftime`, its other defaults, its DO UPDATE, and its RETURNING see the same instant, and the clock is read once. Each insert reads the clock at its own time, never at that of `create table`. An insert that computes no default with `strftime` does not read it.
- **The draws.** `randomblob` in a default draws anew at every computation: for each column, each row, and each statement, in a transaction and outside one. An upsert draws for the row that it proposes, whether or not a row has the key, and `excluded.c` reads those bytes.
- **The order of an insert** is that of [the first step](#the-rules-decided): the refusals, then the defaults in the order of the table, then NOT NULL, the length of the record, and UNIQUE. The first default that fails gives its error, and the defaults after it are not computed. So an insert that fails at NOT NULL or at UNIQUE has drawn already, as in SQLite, and goqite's `id` draws before its `created` fails. A statement that is refused, one that fails before its row is built, and an insert in a read-only transaction draw nothing.
- **The evaluation errors** are those of the two functions, as a `DefaultError` that names the column: `s4ql: time outside the range of the date and time functions in strftime in the DEFAULT of the column q.created` (`expr.ErrTimeRange`) and `s4ql: length of randomblob that is NULL or below 1 in randomblob in the DEFAULT of the column r.z` (`expr.ErrRandomLength`), for a length that arithmetic makes. A length above the length limit, and a text that is too long, such as `hex` of a blob of half the limit, give SQLite's `string or blob too big`.
- **A literal length below 1 in a stored tree.** The pass refuses it, but a commit object may hold such a tree, and `FUNCTION_RANDOMBLOB` means `expr.ErrRandomLength` for it. The evaluator now computes it so, where `expr.Check` gave an internal error.
- **A replay never computes.** The rows of the log hold the computed values. An instance after a restart, and a second instance, compute later defaults from the tree, with their own clock and their own random bytes.
- **Telemetry.** Nothing new.

### Where SQLite differs

- **A time after 9999.** For `default (strftime('%Y'))`, the form without `'now'`, SQLite stores `0000`. s4ql gives its error for both forms; see [date-functions.md](date-functions.md).
- **A length below 1.** SQLite stores a blob of one byte for `default (randomblob(1 - 2))`.
- **A time outside the range where SQLite fails at a constraint.** SQLite computes a `strftime` default outside the range to NULL, or after 9999 to a text such as `0000` for the form without `'now'`, and then gives `NOT NULL constraint failed` on a column that does not take NULL, such as `not null default (strftime('%Y', 'now'))`, or `UNIQUE constraint failed` on a key whose value a row has. s4ql gives its range error there, since its defaults are computed before NOT NULL and UNIQUE. The engine's subtest of the range pins both answers.
- **A length that overflows.** SQLite computes `randomblob(9223372036854775807 + 1)` with a real as the length and gives `string or blob too big`. s4ql gives `integer overflow in +`.

### How the two functions are checked

A test gives s4ql and SQLite one clock and one stream of bytes, as [date-functions.md](date-functions.md) and [randomness.md](randomness.md) describe, so an insert that computes such a default is compared exactly, as any other statement is.

- **The format:** `TestCommitReader` refuses `strftime` of no argument and of two, `randomblob` of two, a blob or an integer as the format, text, a real, or a blob as the length, `randomblob` as the argument of `lower`, `strftime` in a sum, and each on a column of another type. A goqite table round-trips, is in the sample `commit-v0-all.bin`, and seeds `FuzzCommitReader`, and the fuzz writer's expressions have both functions.
- **The statement pass:** `TestCheck` has every accepted form and every refusal above, with its offset, and `TestTypeOf` both types.
- **The lists are tied.** `TestStoredDefault` holds every function of the pass to `stmt.Function.InDefault` exactly where `storedFunctions` has it, so a function in one list and not in the other fails a test and no longer gives an internal error at `create table`.
- **The three places that hold the types of a function are tied.** `TestDefault_typings` in `internal/engine/default_internal_test.go` takes each stored function, a literal of each type as its argument, and a column of each type, and requires the format's reader, the pass, and the evaluator's check to agree on whether the default is taken.
- **The stored meanings:** `TestDefault_meanings` has lines for both functions at a fixed instant and with `fixedrandom.Fill`: goqite's two defaults, NULL through each function, the range of the time, and the length limit.
- **The vectors:** a line of `testdata/default-vectors.txt` whose tree reads the host has one field more, before the value: `now=` and the instant, a Julian day number times 86,400,000, for a tree with `strftime`, and `random=fixed` for one with `randomblob`, both separated by a space where the tree has both. `TestDefault_vectors` requires the field exactly where the tree reads the host. A new section, "FUNCTION_STRFTIME and FUNCTION_RANDOMBLOB (3 and 4)", has 2,176 lines: every specifier alone and in combined formats at 25 edge instants, times outside the range, 21 formats that give NULL, NULL through each function, formats that other functions make, `strftime` at the edges of the limits 32 and 100, lengths of `randomblob` from the smallest integer to the largest, alone and through `hex`, `lower`, and `||`, both functions in one tree, and 1,000 random trees, and last, 10 lines of the order of the range error: after an error of the format, and before the specifiers, and then 4 lines in which NULL comes before `string or blob too big`. No earlier line changed.
- **The engine:** seven subtests of `TestEngine_defaultExpressions`. One runs goqite's table and a table of every form against SQLite at four clocks, with upserts, RETURNING, a replay, and a restart at another clock, after which an insert computes with the new clock and draws twice. One has NULL from `strftime` in a column that takes it and NOT NULL for one that does not, before UNIQUE. One has the range of the time, also where SQLite fails at NOT NULL or UNIQUE after 9999, the lengths of `randomblob`, and `string or blob too big`. One runs under a clock that moves at every read within a statement, and counts one read for each statement. One counts the draws on the counting host. Two more came from the review of #326: one counts the draws of an insert that fails at NOT NULL, from a default and from a given NULL, at UNIQUE, and in DO UPDATE, and none for an upsert in a read-only transaction or one whose DO UPDATE is refused for a type, in its proposed row, in `set`, or in `where`; one runs under a clock that ticks at every read, so that two defaults of a row and DO UPDATE must see one instant.
- **The generated check:** the generator of `TestDifferential_defaults` writes both functions. `defaultGenerator.strftime` writes goqite's format, specifiers alone and together, formats that give NULL (`%Q`, a `%` at the end, `%E`, and `lower` of a format), `||` of two formats, any text expression, and, with the long profile, `%Y` repeated up to the length limit and past it. `defaultGenerator.randomblob` writes small lengths, products, differences below 1, the largest integer plus a number, and, with the long profile, lengths at the limit and at half of it. A `blob` column gets `randomblob` half the time. The run must reach 18 new kinds of `TestDifferential_defaults.kinds`, among them a `create table` whose default calls each function, by where it stands, and an insert that computes one, by its outcome.
- **`FuzzSQL`:** its set-up has a table `d3` with goqite's id, a time, `strftime('%Q')`, `randomblob(4)`, and `strftime('%f') || strftime('%f')`, with a row. Its seeds insert, upsert, give NULL, and create tables with refused and failing defaults. Its clock moves within a statement, so a second read of the clock shows.
- **The rule of the pairs:** `stmttest.DefaultFailure` now walks a default with `stmttest.ExpressionFailure`, which takes an expression that calls `randomblob`. `ConstantFailure` leaves such an expression to its rows, so it found no failure in `default (randomblob(9223372036854775807 + 1))`. The walk reads the length of a blob and never its bytes. `stmttest.JustifyDefault` still requires SQLite to read the text of the default as the pass does. For a default of text or a blob that calls `randomblob` it then takes any value of SQLite, since the arithmetic of such a default is in a length, and SQLite turns the quirk of a length into a blob. It also takes SQLite's `string or blob too big` there, in place of a value, for an evaluation error of s4ql other than `expr.ErrTooLong`.
- **The driver's pair:** the sequence "a default that calls strftime and randomblob" is a seed of `TestSequences`, with goqite's id, a time, upserts, a transaction, NOT NULL from `strftime('%Q')`, a length below 1, and three refusals. A subtest of `TestPair` pins that the pair judges a length below 1 by s4ql's rule, and that it refuses another time or other bytes in a table. `FuzzSequence` has a seed of goqite's table.
- **The core:** `TestTx_CreateTable_defaults` gives back the trees of goqite's id and time, of `randomblob(4)`, of `randomblob` of the largest integer, and of `strftime('%Q')` exactly: in the transaction, after a close and an open, and after a replay into an empty cache.
- **The driver:** a subtest of `TestStrftime` in `conn_test.go` declares goqite's table, inserts directly, prepared, and in a transaction at clocks that go back, and checks the times, the shape `^m_[0-9a-f]{32}$` of each id, and four distinct ids. An instance that replays into an empty cache an hour earlier keeps them and computes its own. `TestDefaults` pins the refusals of `quote`, a modifier of `strftime`, and `random()`.

The planted faults, each taken out again:

| Fault | What fails |
| --- | --- |
| The format's `functions` takes `strftime` of two arguments, or `randomblob` of text | `TestCommitReader` |
| A default's `strftime` reads a new time at each bind | The engine's subtests of goqite's table and of the one instant, and 556 seeds of `FuzzSQL` |
| The instant of an earlier statement, as that of `create table` would be | The engine's subtests of goqite's table, of the range, and of the one instant |
| One draw shared by the columns of a row | The engine's subtests of goqite's table and of the draws, and `TestDifferential_defaults` |
| A NULL from a default skips NOT NULL | The engine's subtest of NULL, `TestDifferential_defaults` (seeds 11, 12, and 27), and the driver pair's sequence |
| After a restart, the values of the first life in place of a new computation | The engine's subtest of goqite's table, at the insert after the restart |
| A stream of zeros for defaults | The driver's subtest of goqite's table, by UNIQUE on the second id |
| `stmt.FuncRandomblob` missing from `storedFunctions` | `TestStoredDefault` and `TestDefault_typings` |
| `randomblob` takes a real in the format's `functions`; `stmt.TypeOf` gives no type for `strftime`; the evaluator types `randomblob` as text | `TestDefault_typings` |
| `%j` one day early; each byte of `randomblob` flipped | `TestDefault_vectors` |

### Once for each row (F10)

F10 is the planted fault of the review of 2026-12-04: a default computed once for each statement and kept for every row. Since 2026-12-23 an insert takes several rows, and two tests tell the fault from the rule:

- `TestEngine_insertRows` requires bytes of its own in each row of one statement, from a default with `randomblob`.
- `TestDifferential_plantedBugs` plants the fault as `rowsDefaultOnce`. The generated tests give every draw the same bytes, so the values do not show it, and the count of the draws does. The simulation does not plant it: the statements of an engine share its draws, so a count belongs to no statement.

The subtest of the draws pins the rest: two columns of one row draw separately, a second statement draws again, in a transaction and outside one, and an upsert draws for its proposed row.

### The oracle and the fixed `randomblob`

The tests give SQLite a `randomblob` whose bytes are a function of the length ([randomness.md](randomness.md)). It is a function of the application, registered without `SQLITE_INNOCUOUS`, and SQLite runs such a function in a schema only where the schema is trusted. SQLite and mattn's copy of it both trust the schema by default (`pragma trusted_schema` gives 1), so the function runs in a DEFAULT, on the connection that creates the table and on any other, and the registration needed no change. With `pragma trusted_schema = 0`, SQLite refuses the insert with `unsafe use of randomblob()`. `TestConn_AddTestRandomblob` in `internal/sqlite` pins both, and `TestRegister` in `internal/sqlite/crosscheck/mattnrandom` the first.

The fixed stream is a function of the length alone, so two rows of goqite's id get the same id on both sides, and the second insert fails with UNIQUE in SQLite and in s4ql. That a default draws new bytes is told only by the counting host.

### What a further function touches

1. A new value of `Function`, with a comment that fixes its meaning, in `proto/s4ql/v1/commit.proto`, and `make generate`.
2. One line in `functions`, the table of signatures in `internal/format/check.go`.
3. One line in `storedFunctions` of `internal/engine/default.go`.
4. One entry in `defaultFunctions` of `internal/sql/stmt/recognize.go`, and a case in `stmt.TypeOf`.
5. The test helpers that write a tree as text: `engine.TreeText` in `internal/engine/memory_internal_test.go` and `treeOf` in `internal/engine/differential_test.go`.
6. Its tests: its lines in `TestDefault_meanings`, which fails until the new value has one, the pin of the list in `TestRecognize_defaultFunctions`, and a section of its own at the end of the vectors. `TestStoredDefault` and `TestDefault_typings` fail until the steps 2 to 4 agree.

## Open

- **A prepared statement whose runs are refused by turns.** The driver's pair decides an insert that computes a default only where every run fails by the rule. A call whose first run is refused for a type before NOT NULL and whose second run succeeds goes to the other rules, which expect NOT NULL first. The same gap is recorded for upserts in [upserts.md](upserts.md).
- **A default whose walk SQLite refuses,** such as one of 200 operands, each a variable of the walk: the pairs judge its refusals and nothing more, counted in the engine's pair as `exact write errors: loose, a walk that SQLite refuses`.
- **The declaration in the state of the engine's pair is read by s4ql's own pass on both sides:** from the tree on the one, and from SQLite's text of the default on the other. A wrong reading of the text would show only at an insert that leaves the column out, which compares the value with SQLite's.
- **The generated check does not count the draws.** Where `TestDifferential_defaults` lowers the length limit and a default calls `randomblob` at it, SQLite's `string or blob too big` comes before or after the draw, and the check does not see which. The engine's subtest of the limit pins those draws by hand.
- **The generated check writes no large length that SQLite would allocate.** Its literal lengths end one above the lowered limit, and beyond them it writes only the largest integer plus a number, which SQLite reads as a real that is too long. A length between the two would make SQLite allocate a large blob in the walk of the pair. The vectors have a length of the largest integer.
- **The excuse of the pairs compares values,** so a misreading of a default that only changes which error comes first, where SQLite computes both readings to NULL, is not found by `stmttest.JustifyDefault`. No test fails when the call of it is taken out of a pair, since a misreading cannot be planted without changing the pass; mutation testing is where that shows.
- **`engine.ComputeDefault`, which computes the vectors, repeats the steps of `insert.compute`** in the tests, so a change of those steps, such as the limit that they pass, shows in `TestDifferential_defaults` and the hand-written tests, and not in the vectors.
- **Mutation testing** has not run over this work.

## The review of 2026-12-04, and the round after it

An independent review of the pull request found no wrong answer, no broken rule, and no hole in the format, and four gaps in the tests and nine minor points. What was done with each:

- **The meanings were pinned by example** (gap 1): three changed meanings of the evaluator passed every test of defaults. The vectors close it. M1 (the right operand computed first) fails 297 vectors, M2 (a product equal to the smallest integer taken for an overflow) 14, and M5 (`lower` of a text exactly as long as the limit allowed) 8.
- **No generated check wrote a default that is an expression** (gap 2): `TestDifferential_defaults` does now. The review's own evaluator is not kept: the pair judges a failing default from SQLite's results of its operators, apart from the engine, and the vectors pin the evaluator's meanings. With the defaults computed in the reverse order of the table, with them computed after the parts of DO UPDATE, or with M1, the run fails ten seeds and stops there; with the defaults computed under twice the limit, two seeds fail, by NOT NULL where SQLite gives `string or blob too big`. M2 needs an exact product that random trees do not draw, which the vectors have.
- **"Once for each row"** (gap 3) could not be judged while an insert had one row. It is since 2026-12-23; see [F10](#once-for-each-row-f10).
- **The pairs excused a default that s4ql's own reading says fails** (gap 4): both now require SQLite to agree, by `stmttest.JustifyDefault`. With the operands of a subtraction swapped in the pass's reading of a default, `TestPair_defaults` and the driver's `TestPair` fail, where they passed before.
- **A syntax error after a default that is not constant** stays as the known gap above.
- **The comment on `Operator` and `Function`** in `commit.proto` now says that `string or blob too big` is SQLite's own error, under the limit of the instance that computes it.
- **The reader takes encodings that the writer never writes:** decided by the format's rule, which promises no canonical bytes; see [storage-formats.md](storage-formats.md).
- **`checkKnown` walked before the depth was checked:** it now stops at the format's limit of nesting, 300 messages then and 2,100 since [the depth became SQLite's](#the-depth-of-a-default-is-sqlites), and `MarshalExpression` says that its tree is one that `CheckCreateTable` took, which bounds its depth.
- **A replay under a lower limit than the writer's says that the log is broken:** this is the error of any statement whose cache's text is over the limit at replay, since slice 11, and stays.
- **`parseDefault` compares the bytes written again:** loud if the marshalling ever changes, so it stays.
- **The path of a refusal of a tree 101 deep** was its whole path, about 2.5 KB: it is now its first and last eight steps, and the number between.
- **The old default in field 4 is refused "as newer"**, and **the count of arguments comes before "not constant"**: no action, as the review says.
- **The cache's encoding** stays: the tree in the table's own `create table`.

## `case` and the functions that give one of their arguments, in a default

Built on 2026-12-23, with the rest of [the step](expressions.md#case-coalesce-ifnull-nullif-and-iif). A default may hold `case`, `coalesce`, `ifnull`, `nullif`, `iif`, and `if`, with conditions inside them.

- **NULL is stored where one of them may give it,** and as a side of a comparison or of `in`. A literal NULL anywhere else stays refused, and so does a default whose every value is NULL.
- **The types are judged when the table is created.** A default that may give a value of another type than its column is refused, also where the values that it gives today would do: `default (iif(1 = 1, 1, 'a'))` on an `int` column. A comparison that may meet two types is refused with advice of its own, since a default has no argument that decides it.
- **A default may give NULL for a column that takes none,** as `default (nullif(1, 1))` on a `not null` column. The insert then fails with SQLite's `NOT NULL constraint failed`, as for `strftime`.
- **The vectors** have a fourth section of 3,463 trees for them, with each operand that is not taken and would fail.

## The review of #326 (`strftime` and `randomblob`), and the round after it

An independent review on 2026-12-04 found no wrong answer, no broken rule, and no hole in the format, and three gaps in the tests and six minor points. What was done with each:

- **Two "draws nothing" cases of upserts were not pinned** (G1): a subtest of `TestEngine_defaultExpressions` now counts the draws of an upsert in a read-only transaction and of one whose DO UPDATE is refused for a type, in its proposed row, in `set`, or in `where`, with those of an insert that fails at NOT NULL. The review's P19 (a `_ = row()`, which draws and drops its error, before the return for a read-only transaction in `build.doUpdate`) and P20 (the same before the refusal of the types of `set`), and the same before the refusal of the types of `where`, each fail that subtest and no other. A `row()` that returns its error at those places fails earlier subtests too, by the order of the errors. A second subtest has the one instant under a clock that ticks at every read; the subtest before it moves the clock only within a statement, which `engine.Options.OnStatement` resets.
- **The vectors did not pin that NULL comes before `string or blob too big`** (G2): the comment of `FUNCTION_STRFTIME` says so, and the second section of the vectors ends in 4 lines at the limit 32 where `%Y` ten times or `%J%J` makes the text too long before a `%Q` or a `%` at the end, each NULL in SQLite and in s4ql. P13 and P17 (too long wins at a `%` at the end, and at an unknown specifier) each fail `TestDefault_vectors` with two lines. The review's lines with a format longer than the limit do not pin the edge: such a literal fails before `strftime` reads it, in SQLite as in s4ql.
- **Nothing bounded the vectors** (G3): `TestDefault_vectors` requires every line to be at most 64 KiB and the file at most 4 MiB, about 30 and 4 times what the file has, and `TestDefault_vectorsOfSQLite` refuses to write a file that breaks either, so a line such as the 380 MB one of this step's history never reaches git.
- **The status in the roadmap, the NULL rule in `internal/format/README.md`, and a difference from SQLite after 9999** were corrected or added.
- **The early return of `stmttest.JustifyDefault`, for a default of text or a blob with `randomblob` that overflows where SQLite gives `string or blob too big`,** stays before the check that SQLite reads the text as the pass does: SQLite fails the very query that would compare the two readings, since it takes the real of the overflow for a length that is too long, so there is nothing to compare. A misreading of such a default would not show there, and no test compares the two readings of this exact form; `TestCheck` pins the pass's reading of arithmetic and of `randomblob` against SQLite where SQLite computes them. The same holds for lengths below 1, which SQLite all turns into one byte.
- **The message "function that a DEFAULT does not take" of `recognize.go`, unreachable from SQL,** stays: it is the seam that the next stored function passes through, and `TestRecognize_defaultFunctions` pins it by taking `hex` out of the list.
- **The NULL guard of `insert.compute`, which no planted fault fails** (P05), stays as a defensive check: no tree that the reader takes gives NULL without `strftime`.

## The depth of a default is SQLite's

Decided by the builder on 2026-12-07, on branch `default-depth`. The first step had bounded the depth of a stored tree at 100 nodes (`format.MaxExpressionDepth`), and the pass refused a deeper default as `DEFAULT deeper than 100`. That bound was chosen for the browser: reading a tree 801 nodes deep overflowed the call stack of WebAssembly in headless Chromium. Markus on 2026-12-07: "Did we just decide a design because of the browser simulator? That's strictly forbidden. The absolute main focus is the real Go code to be used in production." So the bounds are now chosen for the Go code that runs in production, and the simulator copes on its own side.

- **The depth is SQLite's limit, 1,000.** `format.MaxExpressionDepth` and `stmt.MaxDefaultDepth` are 1,000, SQLite's `SQLITE_MAX_EXPR_DEPTH` at its default, which the pass already held every expression to, a default's too. SQLite counts a literal, an operator, and a call as the tree does, and a negative literal as 2 deep where the tree has one literal, so a tree is never deeper than SQLite counts its expression, and no default is refused for a depth that SQLite takes: every default that the pass supports can be stored, read back, and computed. One deeper is SQLite's error, above. A reader still refuses a stored tree deeper than 1,000 as malformed, and the recursion limit of Protocol Buffers in the reader is 2,100, two messages for each node and room for newer versions.
- **The refusal `DEFAULT deeper than 100` is gone,** since no default that the pass takes can be deeper than the bound, and its row is out of the vocabulary of the pass. `stmt.MaxDefaultDepth` stays, as the bound that `TestDefault_bound` ties to the format's.
- **The bound of 10,000 nodes stays.** It was not chosen for the browser: it bounds the work of reading, checking, and computing a default at every insert, against a tree that a malformed or hostile commit object holds. SQLite has no such count; its nearest limit is the length of the statement. A default of more nodes is still `DEFAULT of more than 10,000 literals, operators, and calls`.
- **No version changes.** The cache's layout keeps version 5: an old cache holds trees of at most 100 nodes of depth, which the new reader takes. The commit format stays a draft at version 0, and a reader from before this step refuses a tree deeper than 100 as malformed, which nothing outside the tests meets.
- **Production code did not change for the browser.** The reader, the checks, and the evaluator stay recursive, as they are for every other expression of the engine, whose depth the same limit of SQLite bounds.
- **The simulator copes on its own side.** Its box takes a statement of at most 1000 characters, and a node of an expression takes at least two, an operator and an operand, so the deepest default that it can create and compute is a sum of 466 ones on a column beside the key, within a few nodes of the deepest that it holds at all, and well under the 700 nodes that a browser was measured to read. `internal/simulator/README.md` says so, and the subtest "should take the deepest DEFAULT that a statement of the box holds" of `TestEngine_box` creates that default, has another instance replay it, reads it from the cache after a restart, and computes it in each, in a browser under `make test-browser`. Nothing else writes the commit objects that the simulator reads.
- **Three subtests of `internal/core` do not run in a browser.** They read, check, or refuse trees of 1,000 nodes of depth or more, which overflow a browser's stack: the defaults as deep as the format allows, a default deeper than a commit object holds, and the bytes of such a default. They are in `BROWSERSKIP` of the `Makefile`, with the reason, and run natively everywhere else. The core in a browser is the simulator's, which never makes such a tree.
- **The tests:** `TestCheck` takes a default that SQLite counts 1,000 deep, in six shapes, against SQLite, and refuses each a node deeper where SQLite gives its error, at the offset of the refusal; `TestEngine_defaultExpressions` creates defaults 1,000 deep, computes them after a replay and a restart, and compares the refusal of one a node deeper with SQLite's error; the format's tests write and read trees 1,000 deep, of operations and of calls, and refuse 1,001; and the core's `TestTx_CreateTable_defaults` and `TestDefaultSQL` do the same through the cache. Planted faults: the pass's limit raised to 1,001 fails `TestCheck` (SQLite refuses what the pass took); the format's bound lowered to 999 fails the engine's subtest (the commit refuses the table); the format's bound raised to 1,001 fails six subtests of the format's reader and writer.
