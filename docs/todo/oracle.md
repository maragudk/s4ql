# The oracle

What judges an answer of s4ql in the generated checks, since 2026-12-25. The audit behind it is [oracle-drift-2026-12-25.md](../research/oracle-drift-2026-12-25.md): it found 66 places where a check did not demand SQLite's answer or an error, and five excuses that took almost anything where no model held the statement.

## Every statement is judged (2026-12-25)

- **A statement that no model holds is judged by its text.** `stmttest.Raised` writes the statement again from its own text, so that SQLite says where an operator has a value for which s4ql gives an error: each such operator stands in a `case` that raises, and the conditions of a `where` in one that tests them in the written order. It holds every statement that the parser reads, because it changes nothing but the operators. `judgeText`, in `internal/engine/oracle_test.go`, compares an answer with it:
  - **Rows** must be those of SQLite. Where the length limit or an overflow makes SQLite fail, they are compared with those that SQLite gives without the limit, or with the operators computed in the written order.
  - **The order of the rows** must be one that the `order by` allows. SQLite gives each row with the values of the terms behind it, and rows with the same values can come in any order.
  - **Rows without an error** also fail the check where an operator has an error for a row that s4ql must reach. For a join that is a row for which its other conditions are true, and under a `limit`, only where the select gives fewer rows than it allows, or what is computed before any row. A row that fails in the `where` of one table and sorts before a row that s4ql gave counts under a full `limit` too (`RaisedForm.Failing`).
  - **The rows before an error** must be rows that SQLite gives for the statement with NULL for the operators that fail. The row that fails is none of them, and under an `order by` none before them is left out.
  - **An error of evaluation, `string or blob too big`, or an error of `like`** must be that of an operator of the text, by its message and offset, for a row that some order of reading reaches, or of a value that is computed before the rows.
  - **Another error** must be SQLite's, with its code, message, and offset.
  - **A refusal** must be one that the rules give for the statement, and come before any row. Where they give several, any of them passes: which one comes first is the engine's own order. Where they give one, an answer without a refusal fails.
  - **The count of changes** stays as it was after a `select` and a refusal.
- **The driver's check judges the profile `crossed` in the same way** (`pair.textOutcome`), but for the length limit, which it does not lower, and a `like` whose pattern fails for every row, which it does not demand.
- **An excuse must be a known difference.** Where a model or the text allows another answer than SQLite's, that answer must be what one of the differences of its excuse says, or the check fails (`oracle.disagrees`).
- **Rows are compared with SQLite also where a limit made SQLite fail.** This holds for every model too (`textAnswer`). The model of the limit says alone where s4ql has that error.
- **What s4ql tests first guards the rest.** The text of a statement has three ranks of conditions: one with a value for the whole statement, one on a column of a key or an index, and every other in the written order. The first two around a merged body go before the conditions in it, and the first alone around a streamed one.
- **The operators of JSON are judged so too.** SQLite says of the document why s4ql refuses it, and of the value that a `cast` takes what it is, and at which path (`json-document` and `json-type` in the registry). A text of an error raises that one alone (`Raised.Only`): one operator can fail for one reason in one row and for another in the next, and the direction of a read says which comes first.
- **A join tests its `where` before the `on` of an inner join,** as the [roadmap](../roadmap.md#order-of-rows-and-expressions) says, so an error in the `where` is due for a row that a condition of the `on` drops (`RaisedForm.WhereFirst`).
- **The models that came before still judge what they hold:** they know the access, the directions, and the first error, which the text does not. The text says that an error is due for some row, and not that it is due first.

## The registry of known differences (2026-12-25)

`stmttest.Differences`, in `internal/sql/stmt/stmttest/differences.go`, has an entry for each known difference from SQLite: an id, a class, when it holds as a predicate on what both sides gave, the document and the words that record it, the excuses that cite it, and a statement that shows it on the pinned SQLite, with a statement beside it for which both give the same. `TestDifferences` fails on an excuse of a generated check without an entry, on an entry without a demonstration, on one whose demonstration shows no difference any more, on one whose document lost its words, and on one in what a caller reads without an error that names neither who decided it nor what is open.

A new difference is a new entry, and an excuse in a check is a kind that an entry has in its `Excuses`. The spec allows the class "error where SQLite answers" alone. The others are for Markus to decide.

- **A statement that fails keeps no change in its transaction.** SQLite rolls back the whole transaction with a `string or blob too big` of a statement for which it holds no statement journal, such as a `delete`, and s4ql takes back the statement alone. Markus decided on 2026-12-25 that this stays: "Yes, keep s4ql behaviour". `TestConn_differential` and the simulation draw a lowered length limit, and `oracle.restore` runs the transaction again in SQLite after such an error, so the states compare exactly.
- **The last bit of a sum of reals** can differ on data made to cancel. Decided on 2026-12-25: nothing is refused, and the bits are compared, so the difference stays recorded.

## With the other work of 2026-12-26

SQLite 3.55.0, stable answers, joins of bodies, and answers beside windows were merged under these checks. The checks themselves found no fault of the engine. The review of the merged code did, and each is fixed with a test that fails without it:

- **An order that needs the number of equal rows of a body that joins a `union all`** gave the rows in s4ql's own order. It is refused now unless the order holds the number (`level.describe`). An outer `row_number` over such a join runs over those rows in one order whatever the engine draws (`Query.repeats`).
- **The zero that a group shows beside a left join** could be that of another row than SQLite's. SQLite takes a value from the right of a left join for another one than the same constant from the left, so another `min` or `max` decides on the row, and it runs a left join as an inner one where a condition refuses its NULL. s4ql follows the first (`written.nullRow`) and refuses the second where the sign can show. A search of 120,000 statements with left joins, windows, `having`, and `order by` found no difference after the fix. A wider one of 500,000 found 12 where the zero is that of another path: SQLite turns the left join into an inner one and reads its right side first, as it can for an inner join as the text has it.
- **Two scalar subqueries, each a column of a body of its own, gave one value beside a window function.** `select x.a, y.b, count(*) over () from (select k, (select min(k) from t) as a from t) as x join (select k, (select max(k) from t) as b from t) as y on y.k = x.k` gave `x.a` twice. Each body numbers its subqueries by itself, and the columns that the window carries were compared by the number. This fault came with the merge, and `main` never had it.
- **Two casts that differ in the spelling of their type** were one window where only a later item of the join is a body, so an error of SQLite's was lost. **Two tables that a body joins** were one for the call that decides on a group's zero. **A common table expression that several places share** was read by the draw of the first place where another one numbers its rows (`reading.share`). **A chain of bodies** that each name the one before twice took time and memory that double with each.

A search of 120,000 statements over joins of bodies with subqueries, `union all`, `distinct`, shared common table expressions, groups, and windows then found no other value than SQLite's, but for the sign of 17 zeros that another path of SQLite's gives.

What the checks needed:

- **A refusal is compared as a whole** by a form in `refusals.go` or a line in `advice.txt`, also for the refusals that came in with that work. `stmttest.SameRefusal` compares the ones of a foreign key, and leaves advice behind them unread.
- **The raised text numbers its parameters as SQLite does** (`Raised.parameter`): a parameter that stands in several places keeps its number, or the text runs with the wrong arguments.
- **The driver's check compares the sign of a zero too** (`pair.textRows`), but not where the select shows one of several equal rows. It leaves the sums of the profile `forward` to its models, since they depend on the order of the rows. The engine's checks compare that profile with SQLite's text.
- **The order of the rows of an `insert ... select ... returning` that stay open** is compared only where the select has one possible order.
- **The seeds of `FuzzSQL` are judged by their text too, where they write to tables with foreign keys.** Three excuses there named no known difference. In their place, `CascadeRefusals` says where an `update` must refuse a correlated subquery of a table that its own cascade changes, and the text judges the rest.
- **More refusals have a rule of their own:** a correlated subquery that names a column outside `group by` or beside an aggregate (`CorrelatedRefusals`), an `in` of a `select distinct` ordered by what its list leaves out, and an aggregate of `randomblob` over a body that gives one value two names. A window function over a body is left to the text, and a join of bodies in `FuzzSQL` to the model of those joins.
- **The other sign of a zero can move a row** in the rows that `otherZero` compares, since they come sorted by their texts. So they are sorted again without the signs.

## The profile `crossed`

It has slot 50, and draws two features in one statement: a body, a join, a left join, `distinct`, a window, groups, aggregates, or a write, with a computed, a correlated, or a `like` condition, an `or`, a subquery, a REAL or a BLOB column, and text around the length limit. The other profiles have a model for one feature, and draw what that holds. This one draws what none holds.

## Open

- **What the text does not see.** Rows that are missing before an error. An error in the ON of a left join or in a HAVING, of a statement of several tables. An error in a row that a `limit` cuts. A second row of a scalar subquery beside an operand that is NULL, which SQLite does not run then and s4ql does where the subquery names nothing around it. The order by the position of a column behind a `*`. An error that comes only by an order of reading that s4ql does not use, since `Raised.Dues` tries more orders than the access has. The order of a compound.
- **The offset of a refusal** that a model of a join or a body gives is taken as it is where the model gives no offset itself (`refusedWith`).
- **The columns that a window function carries out of the bodies of a join** (`stmt.Select.CarryItems`) have tests of their own in `TestEngine_windowCarried`, and no generated check draws them: with none carried, 440 sequences of `bodyjoins`, `bodyanswers`, `crossed`, and `windows` pass.
- **Two `union all` in one inner join** give rows that tie in another order than SQLite's, which writes the join once for each arm of the right one. s4ql runs one loop within the other, in the order of the text. The rows are equal but for the sign of a zero, so a `row_number()` or a `limit` over them can show `0.0` where SQLite shows `-0.0`: `select p.z, row_number() over (order by p.a, p.z, x.a, x.z) as n from u as p cross join u as x on x.a = p.a order by n`, with `u` as `select 1 as a, r as z from t union all select 1, r from t`.
- **The sign of a zero** passes where SQLite gives the same rows, to the bit, when it reads the tables by another path (`otherZero`), and so does a sum of reals (`ordersOtherwise`). A sum over a body with a `row_number` that no path orders is compared up to its reals.
- **The offset of SQLite's error is compared where the text judges.** The models of the older profiles compare code and message.
- **`groupTooBig`** takes `string or blob too big` of a grouped `select` by an upper bound on the record of a group, and not by the exact length that SQLite's sorter builds.
- **The driver's check draws no lowered length limit.** Mattn's driver cannot set it for a statement, so its two sides would not be atomic alike.
- **Three things are still unchecked,** which the audit found in the documents: an error in a row before its second match ([ci.md](ci.md)), the access that it reads by ([generated-workload.md](generated-workload.md)), and a misread default that only changes which error comes first ([default-expressions.md](default-expressions.md)).
- **Two differences have no decision:** an added default that makes a row too long, and comments that make a table too long, each in SQLite alone (`added-default` and `table-comments` in the registry). No generated check draws them, and the registry shows both.
