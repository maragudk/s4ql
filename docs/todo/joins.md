# Joins

The [research on joins](../research/joins-2026-12-22.md) compares the alternatives and shows how to ask SQLite for rows in the order that s4ql reads them.

## Decided with Markus

On 2026-12-22 Markus chose three rules.

- **Read the tables in written order.** In `from a join b`, the engine reads `a` first and looks up rows of `b` for each passing row of `a`. It never swaps the tables.
- **Require a lookup on the inner table.** If the primary key and indexes offer no lookup, refuse the statement. Tell the caller which index would help or suggest reversing the tables.
- **Draw a direction per table.** Without `order by`, draw once for `a`, then once for `b`. Use the same inner direction for every outer row. Aggregates read both tables forward.

The same day he chose three more for `left join`, after the [research on left joins](../research/left-join-2026-12-22.md).

- **A left join always runs as a left join.** The engine never turns it into an inner join and always reads the right table, even where that could not change the rows.
- **Only `on` finds rows of the right table.** Where only `where` pins its key, refuse the statement and advise moving the condition into `on` or writing `join`.
- **`right join` and `full join` stay refused.** The refusal of a `right join` says to swap the tables and write `left join`.

## Decided by the lead

On 2026-12-22 the lead chose to support `join`, `inner join`, and `cross join` with `on` between two tables in a top-level `select`. Table aliases and qualified columns also work with one table. Leave `using` for later. `left join` followed the same day in [step 3](#step-3-left-joins). Exclude `natural join` permanently because adding a column to a table could silently change which rows match.

## Step 1

In `select a.k, b.k from a join b on b.parent = a.k where b.k > ?`, an index on `b(parent, k)` lets each outer row pin `parent` and bound `k`. The lookup visits every matching row. With a key on `a.k` alone and no matching index on `b`, writing `from b join a on a.k = b.parent` makes the query possible. A NULL in either operand of `=` never matches. A comparison that would require conversion between text and an integer fails the type check.

The [roadmap](../roadmap.md#order-of-rows-and-expressions) gives the order of conditions, rows, errors, and groups. A joined row needs both primary keys for a total order. A grouped join orders its inputs through the [read spool](operators.md#spooling-reads), even when it groups by columns alone.

The [statement pass](../../internal/sql/stmt/README.md#select) refuses `right` and `full` joins, `natural`, `using`, comma joins, a third table, subqueries as tables, and joins inside subqueries or writes. All join operators require `on`. A bare `cross join` asks for the Cartesian product, which would scan the entire inner table for each outer row. The same syntax rule applies even if a later `where` could supply a lookup. [`distinct`](distinct.md) came later.

## Step 2: fixes from the review

- **Orders of an index suffix.** The loops deliver `order by a.k, b.k` through an index only if the key after the pins is exactly the inner primary key, ascending. `TestJoinDelivery` pins which orders are delivered and which are sorted, and `TestJoinRowsRead` pins that the conditions reach the lookup.
- **Advice that gives a lookup.** A join without a lookup suggests the other order of the tables only where the outer column of an equality leads the primary key or an index of its table. `b.k = a.k + 1` is told that an expression of the outer row cannot supply the key. `TestJoinAdvice` follows each advice and runs the statement.
- **Long rows, a known difference.** Where the loops deliver the order, no sort record is built, so the engine gives a joined row longer than SQLite's length limit. A SQLite that sorts answers `string or blob too big`. SQLite gives the row for a plan that reads in the engine's order, as for [one table](slice-13.md). SQLite 3.54.1 reads so for `order by a.k`, but sorts for the last term of `order by a.k, b.k` when it scans `a`. Where the engine itself sorts joined rows, it checks the length as SQLite does. For one table it does not.

## Step 3: left joins

`left join` and `left outer join` take `on` between two tables in a top-level `select`, with everything the inner join has.

- **Conditions.** `where` on the left table filters each left row first. Each pair of the lookup then passes `on`, whole and in the order of the text, before `where` on the right table. An unmatched left row gives a row of NULLs, which the same `where` filters. On a pair, an inner join tests `where` before `on`. SQLite does the same for a join that it runs as written, and `TestLeftJoinErrors` pins the left one by the first error and the rows before it.
- **`where` can fail on the row of NULLs.** The research expected no error there. `hex(b.v) || hex(a.v) <> 'x'` fails for a long `a.v` in SQLite too.
- **Errors where SQLite rewrites, a known difference.** The rows are always SQLite's, but not always the error. SQLite runs the left join as an inner join where `where` cannot be true of NULL, and then tests `where` before `on`. It drops the join where the right table has at most one match and no column of it is used. In `from a left join b on b.g = a.g and b.w <> 'bad' where b.k > 0 and hex(b.v) <> 'x'`, a pair whose `b.w` is `'bad'` and whose `b.v` is too long for `hex` fails in SQLite, and the engine gives the other rows. With `hex(b.v) <> 'x'` in `on` and `b.w <> 'bad'` in `where` the engine fails and SQLite does not. This follows from the first decision above.
- **Advice.** A `where` equality on a key of the right table is told to move into `on`. The other order of the tables is never advised. `TestLeftJoinAdvice` follows each advice.
- **`randomblob` of NULL.** The engine refuses a NULL length everywhere, so `randomblob(b.k)` fails on a row of NULLs, where SQLite gives one byte. This is the known difference of `randomblob`.
- **Conditions between values.** `on b.k = a.k and 1 = 0` gives every left row with NULLs, and `where 1 = 0` gives no row. The two features were built apart, and their merge gave this without a change to the engine: `joinRows` keeps the conditions of `on` out of those that `emptied` reads. The rule for errors is in the [roadmap](../roadmap.md#order-of-rows-and-expressions). `TestLeftJoinValues`, `TestLeftJoinValueErrors`, and `TestLeftJoinValueLookup` pin it. The lookup runs also where the first condition of `on` is false, by the first decision above: skipping it could change no row and no error there, only the work.
- **Errors beside an index of the right table, a known difference.** In `on b.g = a.g and hex(b.v) <> 'x' and 1 = 0`, the engine tests `hex` first and fails for a text that is too long. SQLite tests `1 = 0` first where it looks `b` up by the index on `g`, which holds all that the condition needs, and gives the rows of NULLs. Where it scans `b`, it fails as the engine does. The choice is SQLite's plan, and the oracle of the tests hides it.
- **Telemetry.** `statement.join.kind` says `inner` or `left`, and `statement.join.unmatched` counts the left rows without a match.

## Step 4: generated checks and planted bugs

The profile `joins` of the generator writes inner and left joins of two tables of its own, and of each with itself, among writes to them. Its sequences reach rows with no match, one, and several, NULL keys on both sides, every kind of lookup, both drawn directions of both tables, and each refusal, whose advice the next call follows. `TestDifferential`, `TestConn_differential`, `TestSimulation`, and the driver's `TestGenerated` run it, each with floors for what it reaches. The [generator's README](../../internal/sql/stmt/stmttest/README.md#joins) has the details.

- **The oracle.** One model, [`stmttest.JoinModel`](../../internal/sql/stmt/stmttest/README.md#the-model-of-joins), judges every generated join by the [roadmap's rules](../roadmap.md#order-of-rows-and-expressions). It writes the join again as the two loops of the engine and compares the refusal, the error, the rows in their order, the rows before an error, and the event's access, order, kind of join, unmatched rows, rows of the spool, and drawn directions. `FuzzSQL` judges its joins by the model too, where it holds the statement.
- **No excuse.** Two differences were known: the error beside an index of the right table, of step 3, and the `exists` in `where` that finds nothing, below. Neither needs an excuse. The model computes constants and subqueries first, as the engine does, and writes a condition between values that counts at its place with the outer key beside it, so SQLite cannot test it ahead of the others. An `exists` that finds nothing becomes a false constant, which empties the statement in the model as in the engine.
- **An inner join beside an empty inner table, a known difference that is new.** SQLite ends an inner join at the first outer row where the inner table is empty. A condition on the outer table that would fail for a later row then never fails. The engine tests it for every outer row, as the roadmap says, and gives the error. The model writes an inner join as a left join without its rows of NULLs, which SQLite runs to the end.
- **Several qualified stars, fixed.** For `select a.*, b.* from t`, the engine named the first missing table and SQLite names the last. A statement with too many columns gives that error first. Fuzzing found the fault, and `TestJoinResultErrors` pins the order.
- **Planted bugs.** Fifteen bugs of the loops are planted for good. The [engine's README](../../internal/engine/README.md#how-it-is-tested) lists them, and [its results](../../internal/engine/README.md#results) say how many of 1,000 seeds find each.

## Step 5: fixes from the second review

- **The errors of a join's select list are SQLite's, with their offsets.** The engine expands the stars, counts the columns, looks up the tables of the subqueries, and then the names of the select list in the order of the text. An ambiguous column of a star fails at its place in that order, as `main.a.k`, and its offset is that of the star. A missing table of a star comes after the table of one subquery only: the first of the text, those of `on` last. A name, an aggregate, or a row value in `on` has no offset (-1), but one inside a subquery of `on` has. `TestJoinResultErrors` compares each with SQLite. A search of 5,280 statements at 1,999, 2,000, and 2,001 columns found no difference.
- **The 49 offsets that the review saw.** Each was an `ambiguous column name`: the engine gave the offset -1, and SQLite gives that of the name or of the star. They are fixed.
- **What the model of joins holds.** It leaves to the direct comparison with SQLite a statement with a subquery that groups, computes, or gives another type than integer, text, or NULL, and one with an expression that it would write with more than 1,000 values, since it writes each operand of an integer operator three or four times. `pair.unmodelled` then also compares the order of the rows under a total `order by`, and refuses an error that nothing in the text can give. The model now computes every element of an `in`, as the engine does. The profile's largest expression in 300 sequences has 8. Twelve `+ 1` in one expression took 2.06 s and take 0.2 ms.
- **Groups of one table.** `PlanGroups` reads names with their table. A grouped select whose `where` computes a value is compared with SQLite directly. An evaluation error in its `where` must be one that a row gives. One after the `where` is only checked against the text.
- **Planted bugs.** `joinInnerBackward` and `joinOuterDirection` accept "with other rows" only in delivered order, where a `limit` cuts the rows. With a fault planted beside them that replaces a row, the old lists took it for the bug in 36 and 37 of 60 seeds, and the new ones fail at the first.

- **A column named twice.** The rules of the generator did not know the refusal of `group by g, a.g` and `order by g, a.g`. `TwiceRule` has it.

## Step 6: names in SQLite's order, aliases, and positions

Built on 2026-12-23 on branch `names-order`. The [roadmap](../roadmap.md#order-of-names) has the rule.

- **Three older faults, fixed.** (a) The tables and the names of `on` came before those of `where`. In `select x.k from a x join b y on exists (select nope from c) and y.k = x.k where y.nope is null`, SQLite names `y.nope`. (b) After a missing name under `is null`, an `and` or an `or` in parentheses on the right of another ends SQLite's lookup, for one table too: `select k from a where no1 is null and (no2 is null and no3 is null)` gives `no1` or `no2`, never `no3`. `stmt.Condition.Grouped` keeps where such a group begins. (c) Of two aggregates in `where` and `on`, SQLite's plan decides which one it names, so the statement is refused as `second aggregate in WHERE and ON`.
- **Where a name is resolved.** The statement pass resolves what the text alone tells. `engine/names.go` resolves the rest once the tables are known: an alias in `group by`, and a name or a position after a `*`. After that the plan is as for the column or the expression written out, so the access, the order, and the spool are too.
- **No attribute of its own in the event.** A term by position or alias reads as the column or the expression that it stands for does, and `statement.access`, `statement.order`, and `statement.spool_rows` say how. `TestNameEvent` compares the events. In `db.query.text` of the span a position is `?`, since it is a literal, as `TestSpanQueryText` pins.
- **Refused, each with its rewrite.** The [statement pass](../../internal/sql/stmt/README.md) lists the messages. `TestNameRefusals` follows each and compares the rows with SQLite's.
- **A term twice, a known difference.** SQLite takes `select * from a x join b y on y.k = x.k order by x.k, 1`, where the second term orders nothing. s4ql refuses it as `column named twice in ORDER BY; leave out the later one`, as before for two names. The offset is now that of the later term, where that of `order by x.k, k` pointed at the star. In `group by g, 1`, where the list writes the column as `a.g`, the message is `column named twice in GROUP BY; write it once, in one spelling throughout the statement`: leaving out one of them leads to the next refusal.
- **A position is one result column.** Of two equal results, `select v*0.0, v*0.0, max(k) from t group by 1` gives the value of the group's first row at that position, and the other from the row of the `max`, which shows in the sign of a zero. For the expression written out and for an alias it is the last equal result, as in SQLite. `stmt.Select.GroupResults` keeps the positions.
- **What a rewrite can change, a known difference.** A grouping term that SQLite sorts by decides which row of the group comes first, also where it is a value or a repetition. Leaving it out, as the messages say, can change the sign of a zero in the result, as in `select v*0.0 as x, max(k) from t group by 1, 1+0 order by 1`. It can also change whether a `sum` overflows, since the rows of the group come in another order. The key itself and the counts stay.
- **Which error comes, where an alias of an aggregate is grouped by.** Inside a larger term, as in `select sum(g) as n from a group by n + 1`, SQLite fails with `misuse of aggregate: sum()`, or with another error if the term is itself a result column. s4ql refuses the alias and does not say which.
- **When the error comes, a known difference.** SQLite gives the errors of positions at prepare, and s4ql when the statement runs, as every error that depends on the tables.
- **Generated checks.** No profile is new. `joins` and `aggregates` draw bare and ambiguous names, aliases that are also columns, positions inside and outside the list, and wrong names in several clauses. `stmttest.Named` resolves names on its own, without the code of the pass, and every model of the generated checks reads the statement through it. A position of GROUP BY, and one of ORDER BY before or without a `*`, comes from the pass, and there the comparisons with SQLite are the check. The kinds begin with `reached: names: ` and `reached: joins: names: `.
- **Planted bugs.** Eleven, whose names begin with `name`, are planted for good; the [engine's README](../../internal/engine/README.md#how-it-is-tested) has them.
- **For joins of three or more tables.** The rule above was measured on two. SQLite adds the `on` of each join to `where` in turn, so the order across several has to be measured when they are built.

## Next and open

- **Agreed, not built: joins of three or more tables.** Markus agreed on 2026-12-23, to be built after the rewrites in the refusal messages and `count(distinct x)`. The [three rules of 2026-12-22](#decided-with-markus) on inner joins carry over unchanged: the written order is the loop order, each table after the first is found by a key or an index or the statement is refused with advice, and without `order by` each table has its own drawn direction. Open for the builder: the order of evaluation across three loops, how a left join's row of NULLs meets a third table, and a search against SQLite and planted bugs of its own, since published outer-join bugs cluster in chains of joins.
- **Later.** Add `using`. A join with `using` must also decide which columns a star shows.
- **Open.** Should an expression of the outer row, such as `a.k + 1`, supply the key of a lookup? The [roadmap](../roadmap.md#order-of-rows-and-expressions) says no today. The values would be exact. The rule would need to say when an error in the expression comes, since it would be computed once per outer row, before any pair and also where no row matches.
- **Open.** The advice for a `limit` without a total order writes the columns of the primary key without the quotes that a name such as `"parent-id"` needs, for one table and for a join. The advice for a missing lookup quotes them.
- **Open.** An `exists` in `where` that finds nothing leaves no row to read (`never`), wherever it stands, as [the select list](select-list.md#step-3-comparisons-and-exists-as-values) has it, for one table and for a join. A scalar subquery between values counts at its place in the text. So `where hex(a.v) <> 'x' and exists (select * from e)` gives no row for a text that is too long for `hex`, where SQLite fails for a left join and for a `delete`, and gives no row for a `select` that it turns into a join with `e`. In the `on` of a left join an `exists` counts at its place.
- **Open.** The tables of the profile `joins` have integer and text columns only, no real or blob.
- **Open.** Where no model holds a join of `FuzzSQL`, an evaluation error is excused if the text has an operator that can fail, whether or not a row makes it fail, and so is a `string or blob too big`. The profile draws no such join.
- **Open.** The model does not compare `statement.join.lookups` and `statement.spool_bytes`, and no `statement.spool_rows` of a grouped join.
- **Open.** How should the engine handle an inner table without an index for the lookup? One option is a spool with a seek by key. When to work further on joins in subqueries is open.
