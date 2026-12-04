# IN of a list

The decisions and notes of the builders of the piece of work "IN of a list". The trial of goqite, migrate, and glue on s4ql of 2026-12-04 ([the research](../research/goqite-on-s4ql-2026-12-04.md)) found that glue's helpers `Helper.In` and `Tx.In` write `select name from users where id in (?, ?)`, which s4ql refused as `IN`. glue is the milestone, not the specification.

## Step 1: `x in (list)` and `x not in (list)`

Built on 2026-12-04 on branch `in-list`, in the statement pass, the evaluator, the engine, and the driver.

```sql
select name from users where id in (?, ?);
delete from t where k in (1, 2, 3);
update t set v = 0 where k in (?, ?) and n > 1;
select k, v in (1, ?), v not in (null) from t;
```

### What is supported

- **In a `where`,** of a `select`, an `update`, a `delete`, `do update`, a scalar subquery, and the subquery of `exists`, alone or joined by `and`: `x in (e1, e2, ...)` and `x not in (e1, e2, ...)`. `x` is the side that a comparison tests: a column, or an expression of arithmetic or text with a column, also `excluded.c` in `do update`. Each element is what the other side of a comparison may be: a literal, `null` among them, a `?`, a column, or an expression with a column or without one. The typed form of the pass is a `stmt.Condition` of `OpIn` or `OpNotIn`, whose elements are in `Condition.List`.
- **As a whole result column** of the select list, also without `from`: `stmt.ExprIn`, with `OpIn` or `OpNotIn` in `Expression.Operator`, and `x` and then the elements in `Expression.Operands`. Each operand is what an operand of a comparison of the select list may be, so `x` needs no column there: `select 1 in (1, 2), ? in (k, 5) from t`. It gives 1, 0, or `null`.
- **The meaning is SQLite's.** `x in (list)` is 1 if `x` equals an element, as `=` compares them; else `null` if `x` or an element is `null`; else 0. `x not in (list)` is 0 for 1, 1 for 0, and `null` for `null`. A `where` leaves the row out for `null` and for 0. So `x not in (1, null)` holds for no row, and `null in (...)` and `null not in (...)` for none. Duplicates in the list change nothing, and a row is given once. A list of one element is `x = element`.
- **Types are exact, as for `=`.** Each element is checked as the value of `x = element`: an element of another type than `x` is refused with the message of that comparison, at the same time, before any value is computed: `a string literal compared with the column users.id of type INT` in the engine, `an integer compared with a real` in the select list, and `argument 2, which is an integer, compared with the column t.s of type TEXT` when the statement runs. Integer and real do not meet, as for `=`. `null` meets every type. Text compares by its bytes, as `=` does with the collation BINARY. The elements are compared with `x` only, never with each other.
- **The longest list** is that of SQLite's limits: 32,766 parameters (`parameter beyond SQLite's limit` for the 32,767th, where SQLite gives `too many SQL variables`), the length of the text, and the depth of the expression. The list has no limit of its own in SQLite or in s4ql.
- **The depth.** IN is one level more than the deepest of `x` and its elements, and NOT IN one more, since SQLite reads it as NOT of IN. SQLite reads a list of one element that is constant, without a column and without `randomblob`, as `x == +element`, so such an element counts one level more. The pass counts as SQLite does, and refuses one level more with `WHERE deeper than SQLite's limit` or `expression deeper than SQLite's limit`; `TestCheck` checks each edge against SQLite.
- **Telemetry:** nothing new. `statement.rows_read` and the access of the event follow the access, which IN does not choose.

### What SQLite gives

Measured with SQLite 3.54.1, its shell and the oracle of the tests.

- **The empty list.** SQLite takes `x in ()` and gives 0, and `x not in ()` 1, also for a `null` `x`: `null in ()` is 0, where every other IN of `null` is `null`. It replaces the expression while it parses, so `x` is dropped unless it calls a function: `select count(*) from t where nosuch in ()` gives 0 and no `no such column`. This is a quirk that the SQL standard does not have (it takes no empty list), so s4ql refuses it, by the spec's rule on what SQLite keeps for compatibility.
- **A list of one constant element** is `x == +element` in SQLite's parser; the `+` takes the affinity away from the element and changes the depth, above. A list of two or more constant elements is a table that SQLite builds once and looks `x` up in. A list with an element that has a column or calls `randomblob` SQLite computes element by element, for each row, and stops at the first element that is equal.
- **Affinity.** SQLite applies the affinity of `x`'s column to the elements: `v in ('10')` holds for the INT 10, where `1 in ('1')` gives 0. s4ql refuses an element of another type than `x`, so the affinity never decides an answer.
- **An element that fails after an element that is equal.** SQLite computes no element after the first that is equal, where it compares element by element: `select 1 in (1, randomblob(2000000000))` gives 1, and `select 1 in (randomblob(2000000000), 1)` gives `string or blob too big`. Where it builds the table of the list, or reads by the key of `x`, it computes every element first: `select k from t where k in (1, 2, randomblob(2000000000))` gives the error. Its overflow and its division by zero give a real and `null`, never an error; they are errors of s4ql's own.

### The rules decided

- **Every element is computed.** s4ql computes `x` and then every element, in the order of the text, also after an element that is equal and beside a `null`, as an operator of arithmetic computes both its operands. So an element that fails fails the statement wherever it stands in the list. Where SQLite would have stopped at an equal element before it, s4ql's error is SQLite's answer or an error ([the spec](../spec.md)); where SQLite fails at an element, s4ql fails there too. s4ql never gives a value where SQLite fails for an element that both compute, and never another value.
- **When the elements are computed.** An element without a column and without `randomblob` is computed once, before the access is chosen and before any row, with the other constants of the `where`, in the order of the text: its error comes also on an empty table and with `limit 0`, as for the value of a comparison. An element with a column, or one that calls `randomblob`, is computed for each row that reaches the condition; `randomblob` draws anew at each call. A literal or an argument that is too long fails with SQLite's `string or blob too big` before anything is computed. In the select list, IN is computed with its row, like a comparison.
- **The access.** IN serves no access in this step: the statement reads by the access that the rest of its `where` gives, and IN filters each row that is read, as a condition with a column does. `where k in (1, 2)` reads the whole table; `where k in (1, 2, 3) and k > 1` reads the range of the key above 1. A filter is always sound. Lookups by key are open, below.
- **The order of rows** is that of the access, by the rules of the roadmap, also under `order by` and `limit`, which come after the filter. An `update` that changes the column that IN tests changes each row once, by the key set of `changeRows`.
- **The checks are those of `x = element`.** The engine builds the condition `x = element` of each element (`elements` in `operator.go`) and runs it through the walk of the names, the lengths, the types, and the constants of a comparison, so each element meets the refusals and the errors of that comparison, at the same time and with the same message. The side `x` is bound with each, and computed once for each row (`condition.in`).
- **Names.** SQLite resolves `x` and then each element, in the order of the text, as the two sides of a comparison; the engine walks them so. A column that the table does not have gives `no such column` for the first in that order.

### What is refused

Each with s4ql's `not supported` error, before any value is computed, at the first token of the refused form unless said:

- The empty list, `x in ()` and `x not in ()`: "empty IN list", at the closing parenthesis.
- `in (select ...)` and `not in (select ...)`: "IN of a subquery". It was "IN".
- `x in t` and `x in f(...)`, a table or a table-valued function: "IN of a table".
- A subquery as an element, also after a sign: "subquery in an IN list", at the element. SQLite reads a list of one subquery as IN of that subquery.
- A row value before IN or as an element: "row value".
- In a `where`, a literal, a `?`, a subquery, or an expression without a column before IN, as in `? in (k, v)`: "value before IN", as for the left side of a comparison. In the select list any operand is taken.
- IN as an operand of an operator, of a call, or of a comparison, in the select list and in a `where`, such as `select k in (1) + 1 from t` or `where k in (1) = 1`: "IN as an operand". In parentheses in the select list, and around a condition of a `where`: "parentheses".
- IN in `set` and in `values`: "IN"; in `order by`: "ordering term other than a column"; in `returning`: "result column other than a column or *".
- An element of another type than `x`: as `x = element` is refused, above.

### The tests

- **The statement pass:** `checkCases` in `internal/sql/stmt` has the typed form of each place and each refusal with its offset, and checks each supported text in SQLite, its names, its rows, and its canonical text, by the helpers of `stmt_test.go`, which know IN. `TestCheck` has the depth of each form at its edge against SQLite, and the longest list. The near misses of the generated tests that had `in (1)` are IN of a subquery now, which stays refused.
- **The evaluator:** `TestBound_Eval_in` and `TestCheck_in` in `internal/expr` pin each fact against SQLite: every type, `null` as `x`, as an element, and both, duplicates, one element, NOT IN, the errors of `x` and of an element before and after an equal one, the draws of every element at each evaluation, and the refusals of types at the check and at the binding.
- **The engine:** `TestEngine_in` in `internal/engine/in_test.go` runs each statement on the engine and on SQLite and compares the rows, the errors, the changes, and the tables: every type of `x`, arguments of each kind, `null`, duplicates, one element, elements that are columns, arithmetic, text functions, and `randomblob`, `and` on either side, `order by`, `limit`, and `limit 0`, subqueries, the select list, an `update` that changes the column that IN tests, a `delete`, `do update`, and the longest list. It checks the access and `rows_read` with the key, an index, the second column of a composite index, and no index; the draws of `randomblob`; an element without a column that fails before any row, also on an empty table; an element with a column that fails before and after an equal one, where SQLite gives a row; the refusal of each element of another type with the message of the comparison; the order of the errors of names against SQLite; and the refused forms.
- **The driver:** `TestIn` in `conn_test.go` runs glue's `where id in (?, ?)` through `database/sql` with arguments of each kind, `null` among them, as a value, prepared and run again with other arguments, in a transaction that rolls back, and an element's evaluation error and the refusals.
- **The fuzzed pairs:** see the step's notes below.

### Open

- **Lookups by key.** IN of the key, or of the leading column of an index, could read by one lookup for each distinct element where every element is computed once, in the place of a filter on the access of the rest of the `where`. What stands in the way: the rows of a lookup for each element come in the order of the elements, or must be merged into the order of the key, and the rules of order ([the roadmap](../roadmap.md#order-of-rows-and-expressions)) and `totalOrder` under `limit` are written for one range; an `update` that changes its own key must not meet a row twice, which `changeRows` ensures today for one access; and the generated checks model the chosen access by `stmttest.ChosenAccess`, which knows one point or one range, and would need IN as a set of points. Duplicates would need to be looked up once.
- **The generated checks.** No generated statement of `internal/sql/stmt/stmttest` has IN yet, so the workload, the simulation, the driver's generated test, the planted bugs, and mutation testing do not reach it.
- **`in (select ...)`,** `not` as an operator, and IN as an operand stay refused.
