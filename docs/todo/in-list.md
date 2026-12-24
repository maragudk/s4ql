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
- **The meaning is SQLite's.** `x in (list)` is 1 if `x` equals an element, as `=` compares them; else `null` if `x` or an element is `null`; else 0. `x not in (list)` is 0 for 1, 1 for 0, and `null` for `null`. A `where` leaves the row out for `null` and for 0. So `x not in (1, null)` holds for no row, and `null in (...)` and `null not in (...)` for none. Duplicates in the list change nothing, and a row is given once. A list of one element has the value of `x = element` (and is still subject to the 1-column record length rule below).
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

- **Every element is computed.** s4ql computes `x` and then every element, in the order of the text, also after an element that is equal and beside a `null`, as an operator of arithmetic computes both its operands. So an element that fails fails the statement wherever it stands in the list. Where SQLite would have stopped at an equal element before it, s4ql's error is SQLite's answer or an error ([the spec](../spec.md)); where SQLite fails at an element for a row that s4ql reads too, s4ql fails there too. An element that calls `randomblob` is computed for each row that reaches IN, so one of a length above the length limit fails only on such a row, and SQLite's outcome for it depends on its plan: on an empty table, `select count(*) from u where k in (1, 2, randomblob(2000000000))` gives 0 in SQLite 3.54.1 where `k` has no index, so that SQLite scans the table, and `string or blob too big` where `k` is the key of a `without rowid` table, so that SQLite computes the list before it looks the key up. s4ql refuses that statement for the type of the blob against an integer, and gives no row for the same with a column of type BLOB, `where b in (x'01', randomblob(2000000000))`, with an index or without one, where SQLite gives no row for a `b` without an index and the error for a `b` that is the key. By the spec's entry "SQLite's plan is not part of the oracle", no row is SQLite's answer for s4ql's order, in which such an element is computed for each row; `TestEngine_in` pins both. `where b = randomblob(2000000000)` is the same case.
- **When the elements are computed.** An element without a column and without `randomblob` is computed once, before the access is chosen and before any row, with the other constants of the `where`, in the order of the text: its error comes also on an empty table and with `limit 0`, as for the value of a comparison. An element with a column, or one that calls `randomblob`, is computed for each row that reaches the condition; `randomblob` draws anew at each call. A literal or an argument that is too long fails with SQLite's `string or blob too big` before anything is computed. In the select list, IN is computed with its row, like a comparison.
- **Record length of text and blob elements.** Any text or blob element of an `in` or `not in` list (of one or more elements) whose 1-column record (`expr.InRecordLength`) exceeds the length limit fails with SQLite's `string or blob too big` — before any row for constant `where` elements (also on empty tables and under `limit 0`), and when evaluated on a row for per-row and select-list elements — without imitating SQLite's ephemeral-index planner rules, so s4ql gives this error even where SQLite's plan avoids an ephemeral index and answers.
- **The access.** IN serves no access in this step: the statement reads by the access that the rest of its `where` gives, and IN filters each row that is read, as a condition with a column does. `where k in (1, 2)` reads the whole table; `where k in (1, 2, 3) and k > 1` reads the range of the key above 1. A filter is always sound. Lookups by key are open, below.
- **The order of rows** is that of the access, by the rules of the roadmap, also under `order by` and `limit`, which come after the filter. An `update` that changes the column that IN tests changes each row once, by the key set of `changeRows`.
- **The checks are those of `x = element`.** The engine builds the condition `x = element` of each element (`elements` in `operator.go`) and runs it through the walk of the names, the lengths, the types, and the constants of a comparison, so each element meets the refusals and the errors of that comparison, at the same time and with the same message. The side `x` is bound with each, and computed once for each row (`condition.in`).
- **Names.** SQLite resolves `x` and then each element, in the order of the text, as the two sides of a comparison; the engine walks them so. A column that the table does not have gives `no such column` for the first in that order.

### What is refused

Each with s4ql's `not supported` error, before any value is computed, at the first token of the refused form unless said:

- The empty list, `x in ()` and `x not in ()`: "empty IN list", at the closing parenthesis.
- `in (select ...)`, `x in t`, and `x in f(...)`: see [step 4](#step-4-x-in-select--and-x-not-in-select-).
- A subquery as an element, also after a sign: "subquery in an IN list", at the element. SQLite reads a list of one subquery as IN of that subquery.
- A row value before IN or as an element: "row value".
- In a `where`, a literal, a `?`, a subquery, or an expression without a column before IN, as in `? in (k, v)`, was "value before IN". Supported since [comparisons between values](expressions.md#comparisons-between-values).
- IN as an operand of an operator, of a call, of a comparison, or of IS, in the select list, in a `where`, and in `set`, such as `select k in (1) + 1 from t`, `where k in (1) = 1`, `where k in (1) is null`, or `set a = (k in (1)) + 1`: "IN as an operand". In parentheses in the select list, and around a condition of a `where`: "parentheses".
- IN as the whole value of `set` and of `values`, in `set` also in one pair of parentheses, as `set a = (k in (1))`: "IN", as IS and EXISTS there are named for what they are. In two pairs, or in parentheses in `values`, "parentheses", as for any value there. In `order by`: "ordering term other than a column"; in `returning`: "result column other than a column or *".
- An element of another type than `x`: as `x = element` is refused, above.

### The tests

- **The statement pass:** `checkCases` in `internal/sql/stmt` has the typed form of each place and each refusal with its offset, and checks each supported text in SQLite, its names, its rows, and its canonical text, by the helpers of `stmt_test.go`, which know IN. `TestCheck` has the depth of each form at its edge against SQLite, and the longest list. The near misses of the generated tests that had `in (1)` are `k in (select k from t)` as a result column now, which stays refused.
- **The evaluator:** `TestBound_Eval_in` and `TestCheck_in` in `internal/expr` pin each fact against SQLite: every type, `null` as `x`, as an element, and both, duplicates, one element, NOT IN, the errors of `x` and of an element before and after an equal one, the draws of every element at each evaluation, and the refusals of types at the check and at the binding.
- **The engine:** `TestEngine_in` in `internal/engine/in_test.go` runs each statement on the engine and on SQLite and compares the rows, the errors, the changes, and the tables: every type of `x`, arguments of each kind, `null`, duplicates, one element, elements that are columns, arithmetic, text functions, and `randomblob`, `and` on either side, `order by`, `limit`, and `limit 0`, subqueries, the select list, an `update` that changes the column that IN tests, a `delete`, `do update`, and the longest list. It checks the access and `rows_read` with the key, an index, the second column of a composite index, and no index; the draws of `randomblob`; an element without a column that fails before any row, also on an empty table; an element with a column that fails before and after an equal one, where SQLite gives a row; the refusal of each element of another type with the message of the comparison; the order of the errors of names against SQLite; and the refused forms.
- **The driver:** `TestIn` in `conn_test.go` runs glue's `where id in (?, ?)` through `database/sql` with arguments of each kind, `null` among them, as a value, prepared and run again with other arguments, in a transaction that rolls back, and an element's evaluation error and the refusals.
- **The fuzzed pairs:** the models of `internal/sql/stmt/stmttest` read IN as its comparisons `x = element`, in its place, for the names, the types, and the refusals (`inComparisons`); as the side and then every element for the order of the errors of a row and of the constants (`sidesOf`), so that each element is a site of arithmetic of its condition, whose guard is the conditions before IN (`ArithmeticSites`, `UpsertSites`); and never as a bound of the access (`ChosenAccess`, `KeyAccess`, `reducedSelectOf`, the guard of `quirkRows`). `ExpressionText` and `whereText` write IN, and `SelectListRefusals` refuses the first element whose sort does not meet the side's. So the pairs of `FuzzSQL`, `FuzzSQL_core`, and `FuzzSequence`, which have seeds with IN, judge it by the rules of comparisons and of arithmetic. `FuzzExpr` generates no IN. The faults planted for the step (a NULL element taken as no NULL, a NULL side equal to a NULL element, an element of another type, the elements computed for each row, the elements after an equal one not computed, IN computed before the conditions before it, LIMIT before the filter, a row changed twice, IN as a lookup of its first element, the empty list taken) each failed `TestEngine_in`, `TestBound_Eval_in`, `TestCheck_in`, or `TestCheck`, and each in the engine but the NULL side also a seed of `FuzzSQL`.

### Open

- **Lookups by key.** IN of the key, or of the leading column of an index, could read by one lookup for each distinct element where every element is computed once, in the place of a filter on the access of the rest of the `where`. What stands in the way: the rows of a lookup for each element come in the order of the elements, or must be merged into the order of the key, and the rules of order ([the roadmap](../roadmap.md#order-of-rows-and-expressions)) and `totalOrder` under `limit` are written for one range; an `update` that changes its own key must not meet a row twice, which `changeRows` ensures today for one access; and the generated checks model the chosen access by `stmttest.ChosenAccess`, which knows one point or one range, and would need IN as a set of points. Duplicates would need to be looked up once. Build it for a list and [a subquery](#step-4-x-in-select--and-x-not-in-select-) together: the values of a subquery are distinct already, and are as constant while the statement reads.
- **The generated checks.** The profiles `joins`, `time`, `or`, and `insubquery` write a few fixed forms of IN of a list. No profile varies its elements, and no planted bug is one of it.
- **`not` as an operator** and IN as an operand stay refused.

## Step 2: the review

An independent review of 2026-12-04 found no wrong answer in the engine, the evaluator, the statement pass, or the driver, and gaps in the tests, which this round closed on the branch `in-list`.

- **The rules that no test pinned,** each now in `TestEngine_in`, which fails with the review's planted fault: the elements with a column in the order of the text (a reversed walk of `condition.in`), a later condition's refusal before IN's constant elements are computed (the constants computed in `build.types`), the part without a column of an element of `do update` before the insert (`build.parts` without `Condition.List`), the draws of an update with `randomblob` in a list (`draws` without the list), and `excluded.c` as an element of `do update` against SQLite (`combinedConditions` without the list).
- **The judges that ignored `Condition.List`** read the side and then each element, in the order of the text: `renumbered` and so `SelectOf`, which panicked on `update t set a = ? where k in (?, ?)`; `walk.leaves`, which measured no element; `walk.rows`, which did not take `randomblob` in an element as an update that checks `NOT NULL` for each row; `MissingColumn`, which now walks IN as one walk, as SQLite does; `hasText`; and in the tests of the engine `conditionTerms` (so `conditionParameters`, `conditionColumns`, `parametersIn`, and the subquery call's `flatten`), `textIn`, and the checks of a long literal in `subqueryFound`. Over the 438,571 statements of `NewSequence(0..3999)`, none of which has IN, each gives what it gave before. `SelectOf` also renumbers the select list of a subquery now, whose parameters it left in place.
- **`ArithmeticSites`** gives the two sides of a condition in the order of the text since step 1, so that, as the review counted, 747 of those statements, of the form `2*3 < k+1`, have their sites in another order than before. No caller depends on the order: each asks whether some site matches (`JustifyWithin`, `quirkRows`, `constantTooLong`, the measures of a text), or counts each site once, so the order stays as it is.
- **The refusals of IN** are one message for one kind of position: "IN as an operand" also for the operand of IS, as `where k in (1) is null`, and "IN" also for one pair of parentheses around the whole value of `set`, as `set a = (k in (1))`.

## Step 3: the nightly's finding in `FuzzCheck`

The nightly run of 2026-12-08 (issue #334, at 9dd2b6aa) failed `FuzzCheck` of `internal/sql/stmt` on `SELECT 0 FROM A00 WHERE A IN (0000000*B)` with `sqlite: no such column: B`. The statement pass was right; the oracle was not. `checkResults` in `stmt_test.go`, the check of a select with a select list, created a column of its table for each column of the side and the value of a condition, but none for a column in an element of the list, so SQLite refused the statement that s4ql had accepted. It takes the columns of every element now, as `subqueryNames` and `expressionsOf` did. The input is a seed of `FuzzCheck` under `testdata/fuzz/FuzzCheck/23375ba1d0e49bbf`, which failed before the fix and passes after it.

The other places of the tests that gather the expressions of a condition were read for the same gap, and the side, the value, and the elements of the list are now gathered in one place, `conditionExpressions`, which `subqueryNames`, `checkResults`, `expressionsOf`, and `conflictExpressions` call. The review found two more gaps of the same kind, both of which failed `FuzzCheck` before this round and pass now, each with a seed. `conflictExpressions`, which `checkUpsert` builds its table from, left out the list of a condition of `do update`: `insert into t (k) values (1) on conflict (k) do update set v = 1 where excluded.v not in (b+1, ?) returning k` gave `no such column: b` (seed `upsert-where-in-list`). `selectParameters`, which numbers the `?` of a subquery that `checkResults` writes a second time for an alias of ORDER BY, left out the list: `SELECT EXISTS (SELECT k FROM u WHERE x IN (?, y+?)) AS e FROM t ORDER BY e` bound two arguments too few (seed `exists-alias-in-list`). `checkWhere`, `checkChange`, and `checkSubqueries` take only the tested column, but they judge only statements without an expression, which `checkExpressions` takes first by `expressionsOf`. The engine's tests and `stmttest` walk the list since step 2. `conditionNames` of the driver's generated test (`drivercheck_test.go`) did not, and does now; no generated statement has IN yet, so it changed no outcome.

Open: `newAnyTable` inserts its own key column, `"s4ql key"`, whatever the statement names, so `SELECT 0 FROM t WHERE "s4ql key" = 1` fails `FuzzCheck` with `duplicate column name: S4QL KEY`. It is older than IN, and no nightly has met it.

Open: `stmttest.MissingColumn` (`internal/sql/stmt/stmttest/rule.go`) does not yet model SQLite's single-element constant `IN`/`NOT IN` unary-`+` rewrite stopping a pending missing-column error (such as `where lower(nosuch) in (hex('a')) and nosuch2 is null`). `engine.build.walkConditions` was updated to match SQLite on 2026-12-16 (branch `fuzz-fixes`), while `stmttest/rule.go` was left untouched to avoid colliding with `count-workload`; no generated statement currently writes `IN` in `WHERE`.

## Step 4: `x in (select ...)` and `x not in (select ...)`

Built on 2026-12-24 on the branch `in-subquery`, for a subquery that is not correlated. The rule is in the [roadmap](../roadmap.md#order-of-rows-and-expressions), the code in the [engine's README](../../internal/engine/README.md#in-of-a-subquery), and the checks in the [generator's README](../../internal/sql/stmt/stmttest/README.md#in-of-a-subquery).

```sql
select name from users where id in (select user_id from orders where total > ?);
delete from t where k not in (select k from u);
select a.k from a join b on b.k = a.k and b.g in (select max(g) from c group by h);
```

### Decisions of IN of a subquery

- **It is a filter and serves no access,** as IN of a list. So the subquery changes neither the order of the rows nor the index that the statement reads by, and an update never meets a row twice through it.
- **The subquery is read once, before the rows,** in the place in the text that it has among the subqueries of the statement, and in the statement's transaction. A write therefore tests its own table as it was before the write. Inside an `or`, the first row or group that reaches the condition reads it, and it is not read at all if none does.
- **The distinct values are kept until the statement ends,** in a [set of values](../../internal/core/README.md#a-set-of-values): in Go up to 1 MiB, and in a temporary database after that. They count against `SpoolLimit`. NULL is a flag beside the set and costs nothing.
- **The body is any select of one column that runs as a statement,** also a join of two tables, which a scalar subquery and `exists` refuse. It keeps the refusals of a statement, such as a `limit` without a total order. An `order by` without a `limit` is checked and then dropped.
- **Types are exact, and the refusal names the rewrite.** A subquery whose column is of another type than `x` is refused with `run the subquery as a statement of its own first, convert its values to the type of the other side in the application, and write them in the list`. A column that is NULL in every row whatever the data, as in `select null from u`, meets every type.
- **More than one column** gives SQLite's `sub-select returns 2 columns - expected 1`, once every name is found and before the names of `returning`.
- **Errors come in SQLite's order:** tables, names, misused aggregates and the number of columns, lengths. Then come s4ql's refusals of types, and then evaluation. SQLite walks the names of the subquery before those of `x`.
- **The event has two attributes for it,** `statement.in.values` and `statement.in.null`. With them an operator sees a `not in` that keeps no row because its subquery gave a NULL, and a set that fills `SpoolLimit`.

### Refusals of IN of a subquery

`TestEngine_inSubqueryRefusals` follows the advice of each and compares the result with SQLite's answer to the refused statement. `t` and `u` have the key `k`.

| Form | Write instead |
| --- | --- |
| `select k from t where a in (select a from u where u.k = t.k)`, correlated | `select distinct t.k from t join u on u.k = t.k and u.a = t.a` |
| `select k from t where n not in (select u.t from u where u.t is not null and u.k = t.k)`, correlated | `select t.k from t left join u on u.t is not null and u.k = t.k and u.t = t.n where u.k is null`, where neither side of the equality is NULL |
| The same in an `update` or a `delete` | Select the keys with that join first, and write them in the list |
| `a in (select a from u union select k from u)`, and `union all` | `a in (select a from u) or a in (select k from u)`; for `not in`, one `not in` for each `select`, joined by `and` |
| `intersect` and `except` | Run each `select` first, combine the rows in the application, and write the values in the list |
| `select a in (select a from u) from t`, and in `do update` | Run the subquery first, and write its values in the list |
| `update t set n = k in (select k from u)` | Select the keys for each value first, then one `update` for each value, in one transaction |

The [README of the statement pass](../../internal/sql/stmt/README.md#in-of-a-subquery) has the messages, and the refusals of the other forms: a subquery inside the subquery, a row value, `in (values ...)`, `in (select 1)`, `in t`, `in f(...)`, and an `order by` or a `distinct` that decides nothing.

### Known differences of IN of a subquery from SQLite

- **The subquery is read although no row needs it.** With `u.k` of 1, `select k from t where k > 99 and k in (select 6 / (k - 1) from u)` gives the error of the division on a table without such a `k`, as [a scalar subquery](slice-15.md) does. SQLite never runs the subquery there.
- **Two errors at once are refused.** `where k in (select k, a from u) and a in (select k, a from u)` and `where k in (select sum(k), count(*) from u where sum(k) = 1)` are refused as `competing subquery errors in WHERE` and `competing errors in a subquery of IN`. SQLite gives one of the errors.
- **A value near the length limit.** `select k from t where 'a' in (select hex(b) from t)`, with a hex text just under the limit, gives `string or blob too big`, and SQLite gives no error. `select k from t where s in (select s || ? from u order by b)` can give that error in SQLite, which sorts by the `order by` that s4ql drops.
- **SQLite can drop a condition with its subquery.** Its `n is null` of a NOT NULL column is false, and the conditions beside that can go before their subqueries are counted. With `n` such a column, `delete from t where (n is null and k in (select k from u) and k not in (select k, a from u)) or k <> 2` runs in SQLite, and s4ql gives `sub-select returns 2 columns - expected 1`. The `select` with that `where` gives the error in both.

Evaluation errors differ as they do everywhere: `a in (select k + 9223372036854775807 from u)` is an overflow, where SQLite computes a real.

### Open after step 4

- **Correlated subqueries.** `in` with a name of the statement around it comes together with a correlated `exists` ([the next forms](next-forms.md)).
- **Lookups by the values.** They come together with lookups by the elements of a list; see [Open](#open) of step 1.
