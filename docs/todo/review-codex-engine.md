# The engine findings of the second codex review

The piece of work: the findings of the review of 2026-12-25, at 1964588a, that are about statements and their answers.

## The fixes

Built by the builder of the piece of work on 2026-12-25. The numbers are those of the review.

- **1. A name that two tables of a subquery have is ambiguous,** and SQLite looks no further out for it. s4ql took it for the column of the statement where the subquery named that column with its table too, and so changed rows. The branch `schema-read` found and fixed the same place on its own, in c332dbad. A search for the class found four more, all wrong errors or refusals and no other answer: a name in a test for `null` before such a subquery (`subqueries.lookup`), the ambiguous name in `order by` and `group by` of the subquery, taken for one outside it (`subqueries.correlate`), the ambiguous name in an aggregate, taken for an aggregate of the statement (`aliasScope`), and the other names of a subquery of `in` that is refused, which were not looked up.
- **3. A scalar subquery with `group by` and `order by` runs in a `select` without `from`,** by the rule that holds elsewhere: without a `limit`, its `order by` decides nothing.
- **7. A `case` in a list of `in` in `returning` computes only the branch that it takes.** SQLite keeps a list of three values or more without a column in a table, and s4ql computed every operand of a `case` in it before the first row.
- **8. The advice for an `update` that collides with itself** is an upsert where a foreign key has or references the columns that it sets. Values that no row has, which the other advice asks for, break the key. For the primary key no rewrite is known, and the message says so.
- **17. A literal before `is null` in `having` is refused.** SQLite's parser replaces the test by its value and drops what `and` joins with a false one, so which names it looks up depends on that. The same form was refused in `case` already.
- **18. A `not exists` after a missing name in a test for `null`** ends the lookup of names, and an `exists` does not. The statement pass also lost the parentheses of an `or` in a subquery that names a column of the statement, which moved the end of the lookup.
- **19. More than 2,000 terms in the `order by` of a compound** fail before any of them is looked up.
- **20 and 21. Two needless refusals of `distinct` run.** The columns of two tables with one alias are told apart by their place, and `p.a + 1` and `a + 1` are one term.
- **22. `k in (select distinct a from p order by k)` is refused,** as the roadmap says, with the advice to leave the `order by` out. A `limit` makes it another statement, whose refusals are older.

## The checks

The profile [`nested`](../../internal/sql/stmt/stmttest/README.md#nested-names) draws these statements. SQLite judges every one, and there is no model: no statement of it fails for a row, and every `order by` is total but for rows that are equal. Ten planted bugs, `nestedNameOutward` to `nestedOrderDropped`, are in the [table of the engine](../../internal/engine/README.md). The two faults of the statement pass, 17 and the parentheses of 18, have hand tests alone, since the bugs are planted in the engine.

The span of a statement got no new attribute. What an operator needs of these statements is there: a wrong name is `statement.outcome` with SQLite's error, and a refusal has its message. The profile compares the outcome and the number of rows of every event.

## Known differences

- **Which of two names of a compound is missed first.** SQLite looks up the tables of every `t.*` with the arm that holds it, and s4ql before the tables of the earlier arms. Both fail, with another name: `select k from nope union select t.* from v` gives `no such table: t` in s4ql and `no such table: nope` in SQLite. The same holds for a common table expression: `with x as (select b from v) select k from x union select t.* from v`.

## Open

- **An `update` under a foreign key whose rows exchange unique values** has no rewrite that s4ql runs as one statement. SQLite has none either: its `update` fails too, in the order in which it changes the rows.
