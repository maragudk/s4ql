# Expressions and functions

What is agreed and not built about expressions and functions, and what is open. The short statement is in [the roadmap](../roadmap.md#expressions-and-functions). The engine evaluates arithmetic with the evaluator of `internal/expr`; [arithmetic.md](arithmetic.md) has the piece of work. The options behind the decisions are in [the feature map](../research/feature-map.md), core gap 1.

- **Agreed with Markus on 2026-11-24, built for arithmetic: an evaluator of s4ql's own.** The engine evaluates expressions itself, in Go. The cache's SQLite does not evaluate them, so the spec's rule that "SQLite does not run the application's SQL" holds for expressions too. The evaluator is checked against SQLite with generated expressions. It may support only a subset of what SQLite supports. Markus: "a, but we might want only a subset of what SQLite supports. In particular, we don't want to copy all quirks that may still be there in the name of backwards compatibility." The option that he did not take was to evaluate expressions in the cache's SQLite, in statements that s4ql writes.
- **Agreed with Markus on 2026-11-24, built for arithmetic: SQLite's answer or an error.** For every expression, s4ql gives the answer that SQLite gives, or an error, and never a different answer. Where SQLite's answer is a quirk, s4ql refuses the expression. So an application written for s4ql also runs unchanged on SQLite. Refused:
  - arithmetic on text, such as `'1' + 1` and `'abc' + 1`;
  - an integer overflow, where SQLite silently gives a float;
  - a division by zero, where SQLite gives null;
  - a comparison of values of different types by SQLite's order of types.

  An integer with a real, such as `1 + 0.5`, works as in SQLite.
- **Agreed with Markus on 2026-11-24, built for time through `strftime` and [the current time](#the-current-time) and for randomness through `randomblob`: time and randomness come from the host.** `'now'` is the host's clock, read once for each statement, so every `'now'` in one statement has the same value. This also holds inside a transaction, where each statement reads the clock again. `strftime(format)` and `strftime(format, 'now')` are built so since 2026-12-03, and the check against SQLite gives both sides the same instant; [date-functions.md](date-functions.md) has the piece of work and what is open in it. Random bytes come from the host's source of randomness, `host.Host.Random`. `randomblob` is built so since 2026-12-04, computed anew for each row and each call; [randomness.md](randomness.md) has the piece of work and what is open in it. The simulation drives both, as the spec has it for time and randomness. A commit records rows, so replay never calls such a function again. For random bytes the check against SQLite compares their type and their length with SQLite's own `randomblob`, and the bytes exactly with one stream of bytes on both sides. The simulation gives the bytes from its seed.
- **Decided by the lead on 2026-11-24: which operators and functions come first is decided by what is needed next,** and the others follow by need. The arithmetic `received = received + 1` in the `set` of goqite's receive is left out of [slice 15](../roadmap.md#slice-15-a-scalar-subquery-in-where), and comes after it.
- **Agreed with Markus on 2026-11-26: the annotation of a statement does not record the time that it read or the random bytes that it drew.** The annotation says what the client sent. What a statement saw is in the rows that it wrote, and it is more than a clock and random bytes: above all the order in which the statement met the rows ([the research note](../research/non-determinism.md)). A partial record would look complete and not be, so it is all or nothing, and all is out of reach. The tests that run annotated statements again take a statement's time, random bytes, and subquery values from test hooks.
- **Decided by the builders of the evaluator and of the engine step of arithmetic on 2026-11-25, built: which error a refused expression gets, and when.** Arithmetic on text or a blob is "not supported", and an overflow, a division by zero, and a real result that is not finite are an evaluation error of their own. An expression without a column is computed once for each run, before any row, so its error comes also where no row is read; one with a column is computed on each row that the rule evaluates. Through the driver, an evaluation error matches `s4ql.ErrEvaluation` and its kind. [arithmetic.md](arithmetic.md#the-engine-and-the-driver) has the details.
- **Decided by the lead on 2026-11-25, built: a NULL that a column or an argument gives in arithmetic gives NULL,** as in SQLite and standard SQL, which is no quirk. The literal NULL stays refused by the pass, as `NULL in arithmetic`, since such an expression is always NULL. The evaluator computes the other operand of a NULL all the same, so its error comes where SQLite gives NULL; [arithmetic.md](arithmetic.md) has the facts.
- **Decided by the builder of the engine step of arithmetic on 2026-11-25, built: the types of an expression in SET and in a comparison.** The rule of exact types holds by four classes, integer, real, text, and blob, and the two sides of a comparison, and a value and its column in SET, must be of one class. Arithmetic never meets text or a blob, so a TEXT or BLOB column beside an expression is refused from the schema, where SQLite converts the number by the column's affinity. [arithmetic.md](arithmetic.md#the-engine-and-the-driver) has the details.

## Comparisons between values

Built on 2026-12-22. A condition may compare two values, neither of which has a column of the statement's tables: `where (select count(*) from u) > 0`, `where ? = 1`. Before, the statement pass refused every such condition as `value compared with a value`, `value before IN`, or `value before IS`. The rule of when it is tested is in [the roadmap](../roadmap.md#order-of-rows-and-expressions), and `stmt.Condition.Tested` holds the value on the left.

- **Where it is allowed.** The `where` of a `select`, an `update`, a `delete`, and a subquery, scalar or of `exists`, the `on` of a join, and the `where` of `do update`. `having` took such conditions before.
- **What is allowed.** Every comparison operator, with a literal, a `?`, an expression without a column, or a scalar subquery on each side; `in` and `not in` with one of them before it, also where an element of the list has a column; and `is null` and `is not null` of a `?` or a scalar subquery. A scalar subquery stays refused inside a subquery, in `having`, and in `do update`, as beside a column.
- **Types.** Both sides must be of one class, integer, real, text, or blob, as beside a column, and NULL meets every class. `1 = '1'`, `1 = 1.0`, and `? = 1` with a text are refused before anything is computed, also behind a false condition. SQLite would order an integer before every text, or convert one of them by the affinity of a subquery's column.
- **When it is tested.** SQLite tests a condition that is constant before it opens the table (`sqlite3WhereBegin`), and one with a subquery or `randomblob` in its loops, in the order of the text. s4ql does the same, but finds the outcome of a condition with a subquery once, and reads no row where nothing before it can fail (`emptied`). The first version emptied the statement for a subquery too, and so gave no row where SQLite fails on a text that is too long in a condition before it; the review found it, and the search did not, since its judge had SQLite test such a condition first as well.
- **Errors of s4ql's own.** It computes every constant and every subquery, also beside a false condition, and in the order of the text, where SQLite may skip one or compute the constants of a later subquery first. So it may give an error where SQLite gives rows, or another of two errors, by the recorded rules.
- **Correlation.** A subquery on either side goes through the check that a subquery beside a column has: a name that only the outer table has makes it correlated. Since [correlated subqueries](subqueries.md#correlated-subqueries-2026-12-24) run, such a condition is tested for each row that reaches it. Any other subquery in a condition between values has one value for the statement.
- **Refused: a literal before `is null`.** SQLite replaces `5 is null` by 0 while it parses, and may drop the conditions beside it before it looks their names up, so the refusal keeps s4ql from giving `no such column` where SQLite answers. An expression without a column there is refused as before, as `binary operator` or `function call`. A `?` and a subquery are not replaced.
- **Refused: a subquery of `*` of more than one column,** as `subquery of * of more than one column beside a value`. SQLite compares two of one width as row values, and for one alone gives an error that depends on its plan.
- **The checks.** `TestEngine_values` has the hand tests of each place, operator, class, access, and error, and `TestEngine_valueSearch` draws statements of all of them against SQLite, 4,000 by default and any number with `-value-statements`. `FuzzSQL` runs the statements between values through the same judge, since the rules of `stmttest` do not read them.
- **The generated workloads** draw comparisons between values since 2026-12-23: in the profile `conditional`, in the `on` and the `where` of joins, which the model of joins holds, and in statements of one table in `TestDifferential` and `TestConn_differential`, which `checkValues` judges; and in a `select` with [the current time](#the-current-time), which is judged against SQLite directly. The simulation and the driver's `TestGenerated` leave those of one table of `conditional` out (`Sequence.NextOfColumns`).
- **Open: the rules of `stmttest` for one table do not read them.** Only `whereRefusals`, `inComparisons`, and `MissingColumn` read `Condition.Tested`. Before the simulation may draw them, `ArithmeticRefusal`, `HasExpression`, `WhereRule`, `WhereCases`, `KeyAccess`, `ChosenAccess`, `CorrelatedRefusal`, and `FirstFailure` need it too.

## The current time

Built on 2026-12-23. `current_timestamp`, `current_date`, and `current_time`, and `datetime()`, `date()`, `time()`, `unixepoch()`, and `julianday()`, each function also with `'now'`, give the time of the statement. The rules of the clock and of the range are those of [`strftime` of the current time](date-functions.md#the-clock), and none is new.

```sql
create table posts (id int primary key, created text not null default current_timestamp, day text default (date())) strict, without rowid;
update posts set created = datetime('now') where day < current_date;
select id, unixepoch() from posts where created <= current_timestamp;
```

- **Functions of their own, not `strftime` rewritten.** A keyword is the function that gives the same value, `current_timestamp` is `datetime()`, and a call has no operand in the typed form. A rewrite would be wrong before the year 0, where `date()` gives `-0005-03-01` and `strftime('%Y-%m-%d')` gives `-005-03-01`, and it could not give an integer or a real.
- **Types.** `unixepoch` is an integer, `julianday` a real, and the others text, by the rule of exact types: `current_date + 1` and `set received = current_timestamp` on an `int` column are refused. No call gives NULL.
- **The places** are those of `strftime`. A `default` takes a keyword bare or in parentheses and a function in parentheses only, as SQLite does, and it is computed at the time of each `insert`.
- **Storage.** A write stores the value, and a replay computes nothing. A default is stored as a call of one of five new functions of the commit format; see [storage-formats.md](storage-formats.md).
- **Telemetry.** Nothing is new. The time is on neither the span nor the event.
- **Refused, with the rewrite in the message.** The message for the select list of a subquery holds for `strftime` too. The time runs [in `values`](writing.md#expressions-in-values-2026-12-23) and [in `returning`](writing.md#expressions-in-returning-2026-12-23), which refused it before.

  | The form | What the message says to write |
  | --- | --- |
  | `(select current_date)` | The time in place of the subquery, or `max()` of it, without `order by` and `limit 1`, where the subquery has a `from`. |
  | `date('2026-12-23')` | Compute the value in the application, and pass it as a `?`. |
  | `unixepoch(created)` | Select the column, and compute the value in the application. |
  | `returning date(created)` | The column, and compute the value in the application. |
  | `(select date(created) from t where k = 1)` | Select the column in a statement of its own, compute the value in the application, and pass it as a `?` in place of the subquery. |
  | `date("now")` | `'now'` in single quotes, or select the column of that name. |
  | `date('now', step)` | Select the column, and compute the value in the application. |
  | `date('now', '+1 day')` | Compute the value in the application, and pass it as a `?`. |
  | `date('now', 'subsec')` | Leave the modifier out, which gives the same value. |
  | `time('now', 'subsec')`, `datetime('now', 'subsec')` | `strftime('%H:%M:%f')`, `date() \|\| ' ' \|\| strftime('%H:%M:%f')` |
  | `unixepoch('now', '-1 day')` | Seconds added or subtracted, as in `unixepoch() - 86400`. |
  | `timediff('now', created)` | Compute the difference in the application. |
  | `default (date('now', '+1 day'))` | Leave the `default` out, and pass the value as a `?` in each `insert`. |

- **Known differences from SQLite,** all from the rules of `strftime`:
  - SQLite reads its clock at each step of a statement, and s4ql once. `select k, strftime(s, 'now') from t`, read slowly, may give several times in SQLite and gives one in s4ql.
  - A time out of range is an error. At a clock past the year 9999, `select date('now')` gives NULL in SQLite, and `select date()` a value from a date of no time at all.
- **The checks.** `TestEngine_currentTime` compares every form in every place with SQLite at nine instants, after a replay too, counts one read of the clock for each statement, and runs the rewrite that each message names. `TestBound_Eval_current` compares the values over the whole range. The profile `time` of [the generator](../../internal/sql/stmt/stmttest/README.md#the-current-time) writes the forms at the last millisecond of a second, an hour, or a day, on a clock that moves within the statement, so that a second read shows. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` run it. Twelve bugs of the time are planted for good; the [engine's README](../../internal/engine/README.md#how-it-is-tested) lists them.
- **Open, all refused today:**
  - an expression in `returning`, the time among them;
  - the time in the select list of a scalar subquery outside an aggregate;
  - a time value other than `'now'`, such as `date(created)`, which grouping by day needs;
  - modifiers, such as `'utc'` and `'+1 day'`;
  - `timediff`;
  - `order by` a time, as `value in ORDER BY` or `expression in ORDER BY` with its rewrite, and an index on one, as `index on an expression`;
  - `current_date is null` in a `where`, as `value before IS`, although it works in a select list.

## `case`, `coalesce`, `ifnull`, `nullif`, and `iif`

Built on 2026-12-23 on branch `case-coalesce`, in the commit format, the statement pass, the evaluator, the engine, and the driver. The lead had put it before [common table expressions](cte.md), since a `left join` to a grouped CTE needs `coalesce`. The roadmap has [what is supported](../roadmap.md#expressions-and-functions) and [what is computed](../roadmap.md#order-of-rows-and-expressions).

### Decisions

- **The arity is SQLite's.** `coalesce`, `iif`, and `if` take two arguments or more, `ifnull` and `nullif` two. Another number is SQLite's error in SQLite and `wrong number of arguments` in s4ql. `iif` of more than three is a chain: `iif(c1, x1, c2, x2, y)`.
- **A value has its own type.** `coalesce(g, 0.5)` gives an integer on one row and a real on another, as in SQLite, and nothing converts the integer. The evaluator knows the types of all values that a `case` or a call may give before it reads a row (`expr.TypeNumber`, `expr.TypeMixed`).
- **Several types are refused where s4ql compares, orders, or stores,** by the rule of exact types, and on every row, also where each row would do. The refusal ends in `write every value that CASE or the function gives with one type, such as 0.0 instead of 0 beside a real`. The parts of one `case` are held apart: `case v when 1 then 'a' else 2 end` compares integers and gives two types.
- **NULL is no type.** `coalesce(null, g)` is an integer, and `nullif(null, 1)` meets every type. A `case` that may give integers and text meets nothing, not even NULL.
- **A condition is that of a `where`:** a comparison, `is null`, `is not null`, or `in`, joined by `and`. SQLite takes any expression there, such as `iif(g, 1, 0)`; s4ql says to write `<> 0`, or `<> 0.0` after a real, since a type decides which one.
- **In a default,** the format has the operators and functions 7 to 19 and 10 to 14 ([storage-formats.md](storage-formats.md)). A default that is NULL whatever is taken is refused, as `default (coalesce(null, null))`, since `default null` says it.
- **Telemetry: nothing new.** `statement.access` and `statement.rows_read` say that a `coalesce` around a column read every row, and `statement.sql` holds the text. An attribute for a form of expression would answer no question that those do not.

### The refusals and what they say to write

`TestEngine_caseAdvice` follows each and compares the answer with SQLite's. The profile `conditional` follows fifteen of them on generated tables.

| Statement | Refusal |
| --- | --- |
| `select iif(g = 1 or h = 2, 1, 0) from t` | `OR in a condition of CASE or iif; write a WHEN for each side, with the same THEN` |
| `select iif(not g = 1, 1, 0) from t` | `NOT in a condition of CASE or iif; write the opposite condition, such as <> for =` |
| `select iif(g between 1 and 2, 1, 0) from t` | `BETWEEN in a condition of CASE or iif; write >= and <= with AND` |
| `select iif(g not between 1 and 2, 1, 0) from t` | `NOT BETWEEN in a condition of CASE or iif; write a WHEN with < and a WHEN with >, with the same THEN` |
| `select iif(g, 1, 0) from t` | `condition of CASE or iif without a comparison; write <> 0 after an integer, or <> 0.0 after a real` |
| `select iif(true, 1, 0)` | `TRUE or FALSE as a condition of CASE or iif; write 1 = 1 or 1 = 0, or "true" <> 0 for a column of that name` |
| `select iif(1 is null, 1, 0)` | `literal before IS in a condition of CASE or iif; write 1 = 1 if it is true, or 1 = 0 if it is false` |
| `select coalesce(g = 1, 0) from t`, `select case g when g = 1 then 2 end from t` | `condition as a value of CASE or a function; write CASE WHEN it is true THEN 1 WHEN its opposite is true THEN 0 END` |
| `select coalesce((select max(g) from t), 0)` | `subquery in an expression; select it alone, with an alias, in a subquery in FROM, and compute with the alias, as in SELECT v + 1 FROM (SELECT (SELECT ...) AS v FROM ...) AS x` |
| `select k from t where coalesce(r, 0) > 1.0`, with `r real` | `a real literal compared with an expression of type integer or real; write every value ...` |
| `select min(coalesce(r, 0)) from t` | `values of several types in min; write every value ...`; also in `max`, `ORDER BY`, `GROUP BY`, and `DISTINCT` |
| `create table t (k int primary key, v real default (coalesce(1.0, 0)))` | `DEFAULT of values of several types; write every one with the type of the column, such as 0.0 instead of 0 for a REAL column` |
| `create table t (k int primary key, v int default (iif(1 = 1.0, 1, 2)))` | `comparison of values of several types in a DEFAULT; write them with one type, such as 0.0 instead of 0 beside a real` |

### Known differences from SQLite

Each is SQLite's answer or an error.

- **A division by a literal 0 is refused from the text,** also in an operand that is not taken: `select coalesce(1, 1 / 0)` gives `division by zero`, and SQLite 1. The rule is that of arithmetic. `1 / (1 - 1)` in its place is computed only where it is taken, and both give 1. A literal length of `randomblob` below 1 is refused from the text in the same way, also in `coalesce(b, randomblob(0))` and `randomblob(coalesce(g, 0))`.
- **A literal longer than the length limit** fails when it is bound, also in an operand that is not taken, as everywhere.
- **SQLite computes a constant part of a larger expression once, before the rows,** where the part has no function: `select k from t where k >= 0 or s || (? || ?) = 'x'` fails there with `string or blob too big` for two long arguments, although the first side is true for every row, and s4ql gives the rows, which are SQLite's without the limit. [text-functions.md](text-functions.md) has the same for an `and`. In an operand that `coalesce` does not take, as in `select coalesce(s, ? || ?) from t`, both give the rows. It is `constant-part` in `stmttest.Differences`, which lists every case where s4ql gives an answer and SQLite an error.
- **Every element of `in` is computed,** also inside a condition of a `case`: `select iif(g in (g, 1 / (1 - 1)), 1, 0) from t` fails, where SQLite stops at the equal element.
- **An overflow and a division by zero in an operand that is taken** are errors, where SQLite gives a real and NULL: `select coalesce(1 / (1 - 1), 5)` fails, and SQLite gives 5.

### The checks

- **The evaluator:** `TestDifferential_choice` in `internal/expr` draws trees with the forms at every level, and `choice_test.go` pins each rule with a host that counts the draws of `randomblob`, which is how "`v` is computed once" is seen.
- **The profile `conditional`** of `stmttest` draws them in every place, on two tables of its own and a join. [Its README](../../internal/sql/stmt/stmttest/README.md) has the rules. An operator inside an operand that is not taken justifies no error: `stmttest.ComputedWhere` gives the condition in SQL that a `case` computes it.
- **Nine planted bugs,** through `expr.Env.Fault`, in [the engine's README](../../internal/engine/README.md).
- **Not planted: `v` of `case v when` computed for each branch.** Only a call of `randomblob` in `v` shows it, and the tests give both sides bytes that are a function of the length, so it changes no value. `choice_test.go` counts the draws.

### Open

- **An expression before `is null` in a `where`** is refused as it was, as `function call` and `CASE`: `where nullif(g, 1) is null`. It has no advice yet. `where case when nullif(g, 1) is null then 1 else 0 end = 1` runs. It is a rule of every expression there, and SQLite's reason for it, that it replaces such a test while it parses, holds for literals alone.
- **A subquery inside a `case` or a function,** as `coalesce((select max(n) from t), 0)`. Its rewrite is two statements. When it is built, SQLite's rule is that it is computed only when it is taken, and [the rule of the subqueries](../roadmap.md#order-of-rows-and-expressions) is that each is computed once before the rows.
- **The advice for a subquery does not reach a term of `group by`.** `select coalesce(g, (select max(n) from u)), count(*) from t group by coalesce(g, (select max(n) from u))` is refused with the advice to pass the value as an argument. The two arguments are then two parameters, so s4ql refuses `g` as a column outside `group by`. The value written as a literal in both places runs.
- **`or` in a condition of a `case` or of `iif`** is refused, with the advice to write a `when` for each side. [`or`](or.md) is built for `where`, `on`, and `having` alone.
