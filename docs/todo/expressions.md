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
- **Decided by the lead on 2026-12-23, agreed, not built: `coalesce` and `case`,** before [common table expressions](cte.md). Neither is supported today, neither has a rewrite, and a `left join` to a grouped CTE needs `coalesce`, since a missing group gives NULL.

## Comparisons between values

Built on 2026-12-22. A condition may compare two values, neither of which has a column of the statement's tables: `where (select count(*) from u) > 0`, `where ? = 1`. Before, the statement pass refused every such condition as `value compared with a value`, `value before IN`, or `value before IS`. The rule of when it is tested is in [the roadmap](../roadmap.md#order-of-rows-and-expressions), and `stmt.Condition.Tested` holds the value on the left.

- **Where it is allowed.** The `where` of a `select`, an `update`, a `delete`, and a subquery, scalar or of `exists`, the `on` of a join, and the `where` of `do update`. `having` took such conditions before.
- **What is allowed.** Every comparison operator, with a literal, a `?`, an expression without a column, or a scalar subquery on each side; `in` and `not in` with one of them before it, also where an element of the list has a column; and `is null` and `is not null` of a `?` or a scalar subquery. A scalar subquery stays refused inside a subquery, in `having`, and in `do update`, as beside a column.
- **Types.** Both sides must be of one class, integer, real, text, or blob, as beside a column, and NULL meets every class. `1 = '1'`, `1 = 1.0`, and `? = 1` with a text are refused before anything is computed, also behind a false condition. SQLite would order an integer before every text, or convert one of them by the affinity of a subquery's column.
- **When it is tested.** SQLite tests a condition that is constant before it opens the table (`sqlite3WhereBegin`), and one with a subquery or `randomblob` in its loops, in the order of the text. s4ql does the same, but finds the outcome of a condition with a subquery once, and reads no row where nothing before it can fail (`emptied`). The first version emptied the statement for a subquery too, and so gave no row where SQLite fails on a text that is too long in a condition before it; the review found it, and the search did not, since its judge had SQLite test such a condition first as well.
- **Errors of s4ql's own.** It computes every constant and every subquery, also beside a false condition, and in the order of the text, where SQLite may skip one or compute the constants of a later subquery first. So it may give an error where SQLite gives rows, or another of two errors, by the recorded rules.
- **Correlation.** A subquery on either side goes through the check that a subquery beside a column has: a name that only the outer table has is refused as `correlated subquery`, and a name with a table is refused by the statement pass. So every subquery in a condition between values has one value for the statement.
- **Refused: a literal before `is null`.** SQLite replaces `5 is null` by 0 while it parses, and may drop the conditions beside it before it looks their names up, so the refusal keeps s4ql from giving `no such column` where SQLite answers. An expression without a column there is refused as before, as `binary operator` or `function call`. A `?` and a subquery are not replaced.
- **Refused: a subquery of `*` of more than one column,** as `subquery of * of more than one column beside a value`. SQLite compares two of one width as row values, and for one alone gives an error that depends on its plan.
- **The checks.** `TestEngine_values` has the hand tests of each place, operator, class, access, and error, and `TestEngine_valueSearch` draws statements of all of them against SQLite, 4,000 by default and any number with `-value-statements`. `FuzzSQL` runs the statements between values through the same judge, since the rules of `stmttest` do not read them.
- **Open: the generated workloads draw no comparison between values,** so the simulation and the nightly's differential test do not reach them, but for those of [the current time](#the-current-time) in a `select`, which are judged against SQLite directly. Of the rules in `stmttest`, only `whereRefusals`, `inComparisons`, and `MissingColumn` read `Condition.Tested`. Before a profile may draw them, `ArithmeticRefusal`, `HasExpression`, `WhereRule`, `WhereCases`, `KeyAccess`, `ChosenAccess`, `CorrelatedRefusal`, and `FirstFailure` need it too.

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
- **Refused, with the rewrite in the message.** The messages for `values`, `returning`, and the select list of a subquery hold for `strftime` too, which was a `function call` in `values` and a `result column other than a column or *` in `returning`.

  | The form | What the message says to write |
  | --- | --- |
  | `values (current_timestamp)` | Leave the column out and declare it with a `default`, or pass the value as a `?`. |
  | `returning current_timestamp` | A `select` of the time, as a statement of its own, or a column that the statement stores it in. |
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
  - an expression in `values`, the time among them, and in `returning`;
  - the time in the select list of a scalar subquery outside an aggregate;
  - a time value other than `'now'`, such as `date(created)`, which grouping by day needs;
  - modifiers, such as `'utc'` and `'+1 day'`;
  - `timediff`;
  - `order by` a time, as `value in ORDER BY` or `expression in ORDER BY` with its rewrite, and an index on one, as `index on an expression`;
  - `current_date is null` in a `where`, as `value before IS`, although it works in a select list.
