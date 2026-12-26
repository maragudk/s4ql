# The engine findings of the second codex review

The piece of work: the findings of the review of 2026-12-25, at 1964588a, that are about statements and their answers.

## The fixes

Built by the builder of the piece of work on 2026-12-25. The numbers are those of the review.

- **1. A name that two tables of a subquery have is ambiguous,** and SQLite looks no further out for it. s4ql took it for the column of the statement where the subquery named that column with its table too, and so changed rows. The branch `schema-read` found and fixed the same place on its own, in c332dbad. A search for the class found three more, all wrong errors or refusals and no other answer: a name in a test for `null` before such a subquery (`subqueries.lookup`), the ambiguous name in `order by` and `group by` of the subquery, taken for one outside it (`subqueries.correlate`), and the other names of a subquery of `in` that is refused, which were not looked up.
- **3. A scalar subquery with `group by` and `order by` runs in a `select` without `from`,** by the rule that holds elsewhere: without a `limit`, its `order by` decides nothing.
- **7. A `case` in a list of `in` in `returning` computes only the branch that it takes.** SQLite keeps a list of three values or more without a column in a table, and s4ql computed every operand of a `case` in it before the first row.
- **8. The advice for an `update` that collides with itself** is an upsert where a foreign key has or references the columns that it sets. Values that no row has, which the other advice asks for, break the key. The upsert finds a row by the primary key, or by another unique `not null` column where the `update` sets that key. Without one, no rewrite is known, and the message says so. Rows that exchange values are in the upsert twice, first with values that no row has.
- **17. A literal before `is null` in `having` is refused.** SQLite's parser replaces the test by its value and drops what `and` joins with a false one, so which names it looks up depends on that. The same form was refused in `case` already.
- **18. A `not exists` after a missing name in a test for `null`** ends the lookup of names, and an `exists` does not. The statement pass also lost the parentheses of an `or` in a subquery that names a column of the statement, which moved the end of the lookup.
- **19. More than 2,000 terms in the `order by` of a compound** fail before any of them is looked up.
- **20 and 21. Two needless refusals of `distinct` run.** The columns of two tables with one alias are told apart by their place, and `p.a + 1` and `a + 1` are one term.
- **22. `k in (select distinct a from p order by k)` is refused,** as the roadmap says, with the advice to leave the `order by` out. A `limit` makes it another statement, whose refusals are older.

## Found beside them

- **Another answer: a term of a subquery was taken for one that differs in the table of a name.** `select k from t where k in (select distinct 2 * t.k - k from u order by 2 * k - k limit 1)` ordered by the result column, although `t.k` is a column of the statement and `k` one of `u`, and gave another row than SQLite. The same held for `group by`, `having`, and an aggregate that the text repeats, also in a subquery used as a value. The pass took a name with a table and one without it for one column. It now looks whether the subquery has that table (`recognizer.outside`), and refuses such terms. Where no table of the subquery has the column, the two are one term, so the message says to write the table in both, or else what holds for two terms. The pass cannot see that a table of the subquery has the alias of one outside it but not the column, so the engine refuses that (`sharedName`), with the advice to rename the alias. Two calls of `min` or `max` that differ so are refused too, since the last new one decides the row that a group shows.
- **A column of the statement goes on in a lookup after a missing name** in `like`, as the sole element of `in`, and in the terms of `group by` and `order by`, as it does elsewhere. A literal ends the lookup there.
- **A subquery with an aggregate of the statement is refused before any other name is looked up** (`subqueries.unordered`), in `in`, and elsewhere where it has a `having`. SQLite takes `k in (select max(v.b) from t having count(k) > 0)` for a subquery without an aggregate, and gives `HAVING clause on a non-aggregate query`. s4ql went on to a later name, and gave the error of that. The same holds for an alias of the statement that is an aggregate, or that the subquery has too, in `in`, and for one of a window function in any subquery. Two attempts to give SQLite's error there instead each missed further cases, and every one of these statements is refused or fails anyway.

## The checks

The profile [`nested`](../../internal/sql/stmt/stmttest/README.md#nested-names) draws these statements. SQLite judges every one, and there is no model: no statement of it fails for a row, and every `order by` is total but for rows that are equal. Eleven planted bugs, `nestedNameOutward` to `nestedAscending`, are in the [table of the engine](../../internal/engine/README.md). The faults of the statement pass, 17, the parentheses of 18, and the terms that differ in a table, have hand tests and forms of the profile, but no planted bug, since those are planted in the engine.

The span of a statement got no new attribute. What an operator needs of these statements is there: a wrong name is `statement.outcome` with SQLite's error, and a refusal has its message. The profile compares the outcome and the number of rows of every event.

## Known differences

- **Which of two names of a compound is missed first.** SQLite looks up the tables of every `t.*` with the arm that holds it, and s4ql before the tables of the earlier arms. Both fail, with another name: `select k from nope union select t.* from v` gives `no such table: t` in s4ql and `no such table: nope` in SQLite. The same holds for a common table expression: `with x as (select b from v) select k from x union select t.* from v`.
- **Which misuse of an aggregate is named,** where the `group by` of a scalar subquery has an alias of its own aggregate that is one of the statement: `select (select v.b from t limit 1) as z from v where k = (select min(abs(z)) as z from t group by z)` gives `aggregate functions are not allowed in the GROUP BY clause` in s4ql and `misuse of aggregate: min()` in SQLite. This is older than this piece of work.
- **An error of a value that no row needs.** SQLite never computes a column of a subquery in `from` that nothing reads, and so runs `select 1 from (select (select * from v) from t) as x`, where s4ql gives `sub-select returns 3 columns - expected 1`. This is older than this piece of work.

## Open

- **The advice for an alias of an aggregate in a scalar subquery or in `exists`** is to write the expression in its place, where it would be an aggregate of the subquery: `select count(*) as z from v where exists (select 1 from u where k = z)`. SQLite fails these statements with a misuse of the aggregate, so no answer is lost. The message for `in` fits here too, but the rules of the generated checks (`stmttest.CorrelatedRefusals`, `JoinModel.lateral`) predict the older one and would have to learn it. This is older than this piece of work.
- **The advice for an `order by` of a comparison** that differs from a term of the `group by` in the table of a column, in a subquery with a `limit`, is to read the rows without the `group by` and choose in the application. It does not say that the values of the row around the subquery are then arguments.
- **The advice of finding 8 under `on update cascade`.** Where every key that references the columns cascades, and no key without the action holds for the columns below, the two updates of the other advice run: the children follow. The message still gives the upsert, or says that no rewrite as one statement is known. It could give the two updates there.
