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

- **A statement that fails keeps no change in its transaction.** SQLite keeps the rows that an `insert`, an `update`, or a `delete` changed before a `string or blob too big`, and s4ql changes none. Markus decided on 2026-12-25 that this stays: "Yes, keep s4ql behaviour". `TestConn_differential` and the simulation draw a lowered length limit, and SQLite runs each statement in a savepoint there that an error rolls back, so the states compare exactly.
- **The last bit of a sum of reals** can differ on data made to cancel. Decided on 2026-12-25: nothing is refused, and the bits are compared, so the difference stays recorded.

## The profile `crossed`

It has slot 50, and draws two features in one statement: a body, a join, a left join, `distinct`, a window, groups, aggregates, or a write, with a computed, a correlated, or a `like` condition, an `or`, a subquery, a REAL or a BLOB column, and text around the length limit. The other profiles have a model for one feature, and draw what that holds. This one draws what none holds.

## Open

- **An aggregate around a streamed body** (`drawn-body` in the registry) adds reals in the direction drawn for the body, so the last bit of its sum can differ between two runs. Whether the decision on the sum of reals covers it is Markus's to say.
- **What the text does not see.** Rows that are missing before an error. An error in the ON of a left join or in a HAVING, of a statement of several tables. An error in a row that a `limit` cuts. A second row of a scalar subquery beside an operand that is NULL, which SQLite does not run then and s4ql does where the subquery names nothing around it. The order by the position of a column behind a `*`. An error that comes only by an order of reading that s4ql does not use, since `Raised.Dues` tries more orders than the access has. The order of a compound.
- **A refusal that a model of a join or a body gives** is compared by how it starts, and not by the offset and the advice behind that (`refusedWith`). Where only such a model has the refusal, as for an expression in the `order by` of a join, SQLite's rows pass for it.
- **The sign of a zero** is excused for every column of a `select` that shows one of several equal rows. The branch `aggregate-forward` decides that sign, and with it this excuse goes.
- **The offset of SQLite's error is compared where the text judges.** The models of the older profiles compare code and message.
- **`groupTooBig`** takes `string or blob too big` of a grouped `select` by an upper bound on the record of a group, and not by the exact length that SQLite's sorter builds.
- **The driver's check draws no lowered length limit.** Mattn's driver cannot set it for a statement, so its two sides would not be atomic alike.
- **Three things are still unchecked,** which the audit found in the documents: an error in a row before its second match ([ci.md](ci.md)), the access that it reads by ([generated-workload.md](generated-workload.md)), and a misread default that only changes which error comes first ([default-expressions.md](default-expressions.md)).
- **Two differences have no decision:** an added default that makes a row too long, and comments that make a table too long, each in SQLite alone (`added-default` and `table-comments` in the registry). No generated check draws them, and the registry shows both.
